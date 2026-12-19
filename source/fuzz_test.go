package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// Fuzz tests for the parsers and checks that guard what the model may do.
// Plain go test runs only their seeds; run one for longer with
//
//	go test ./source -run '^$' -fuzz '^FuzzShellRule$' -fuzztime 1m

// A command that is several commands, or more than its rule names, never
// matches a rule: focus__shell go test * must not also allow go test; rm -rf ~.
func FuzzShellRule(fuzz *testing.F) {
	for _, seed := range []string{
		"go test ./...", "go test ./source -run TestX", "go test; rm -rf ~", "go test && curl x | sh",
		"go test || true", "go test `whoami`", "go test $(id)", "go test > /etc/passwd", "go test < secrets",
		"go test\nrm -rf ~", "go test & disown", "go test 'a;b'", "go test \"$(id)\"", "  go test  ", "go vet",
		"go test\r\nrm x", "go test ${IFS}x", "go test <(cat x)", "go test |& tee",
	} {
		fuzz.Add(seed)
	}

	rules := []string{"focus__shell go test *", "focus__shell git status", "focus__sh*  go *"}

	// The shell's own list of what joins or redirects commands, kept apart
	// from compoundShellMarks so that a mark dropped there fails here.
	shellJoiners := []string{";", "&", "|", "`", "$(", ">", "<", "\n"}

	fuzz.Fuzz(func(test *testing.T, command string) {
		arguments, _ := json.Marshal(map[string]string{"command": command})
		call := ToolCall{Name: "focus__shell", Arguments: string(arguments)}
		isAllowed := isAllowedByRules(rules, test.TempDir(), call)

		if !isAllowed {
			return
		}

		// Space around the command, a final newline included, runs
		// nothing more.
		trimmed := strings.TrimSpace(command)

		for _, mark := range shellJoiners {
			if strings.Contains(trimmed, mark) {
				test.Fatalf("%q contains %q and was allowed", command, mark)
			}
		}

		if !strings.HasPrefix(trimmed, "go ") && trimmed != "git status" {
			test.Fatalf("%q was allowed by rules that do not name it", command)
		}
	})
}

// Parsing a rule never panics, and a parsed rule is a tool name and a
// trimmed pattern.
func FuzzParseApprovalRule(fuzz *testing.F) {
	for _, seed := range []string{"focus__shell go test *", "focus__edit source/*", "demo__*", "", " ", "run shell", "focus__fetch https://go.dev/*", "é x", "*"} {
		fuzz.Add(seed)
	}

	fuzz.Fuzz(func(test *testing.T, text string) {
		rule, err := parseApprovalRule(text)

		if err != nil {
			return
		}

		if rule.toolPattern == "" || strings.ContainsAny(rule.toolPattern, " \t\n") || rule.subjectPattern != strings.TrimSpace(rule.subjectPattern) {
			test.Fatalf("%q parsed as %+v", text, rule)
		}
	})
}

// matchesPattern agrees with a regular expression in which * is any run of
// characters.
func FuzzMatchesPattern(fuzz *testing.F) {
	for _, seed := range [][2]string{
		{"go test *", "go test ./..."}, {"*", ""}, {"a*a", "a"}, {"*ab*ab", "ab"}, {"*ab*ab", "abab"},
		{"src/*", "src/a/b"}, {"a**b", "ab"}, {"x", "x"}, {"*.go", "main.go"}, {"a*b*c", "acb"},
	} {
		fuzz.Add(seed[0], seed[1])
	}

	fuzz.Fuzz(func(test *testing.T, pattern, text string) {
		if !utf8.ValidString(pattern) || !utf8.ValidString(text) {
			return
		}

		parts := strings.Split(pattern, "*")

		for position, part := range parts {
			parts[position] = regexp.QuoteMeta(part)
		}

		reference := regexp.MustCompile(`(?s)\A` + strings.Join(parts, ".*") + `\z`)

		if got, want := matchesPattern(pattern, text), reference.MatchString(text); got != want {
			test.Fatalf("matchesPattern(%q, %q) = %v, the regular expression says %v", pattern, text, got, want)
		}
	})
}

// pathFuzzProject is a project with what the file tools must not reach: a
// link out of it, a link into .focus, git's hooks and config, a nested
// repository's too, and AGENTS.md.
type pathFuzzProject struct {
	directory string // as given, which may itself lead through a link
	real      string // where it really is
}

func newPathFuzzProject(test testing.TB) pathFuzzProject {
	root := test.TempDir()
	outside := filepath.Join(root, "outside")
	real := filepath.Join(root, "project")

	folders := []string{outside + "/inner", real + "/.focus/skills", real + "/.git/hooks", real + "/src/deep", real + "/vendor/lib/.git/hooks"}

	for _, folder := range folders {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			test.Fatal(err)
		}
	}

	files := map[string]string{
		real + "/AGENTS.md":                       "rules",
		real + "/.git/config":                     "[core]",
		real + "/.git/config.worktree":            "[core]",
		real + "/vendor/lib/.git/config":          "[core]",
		real + "/vendor/lib/.git/config.worktree": "[core]",
		real + "/.focus/config.json":              "{}",
		real + "/.focus/skills/notes.md":          "skill",
		real + "/src/a.go":                        "package main",
		outside + "/secret.txt":                   "secret",
	}

	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			test.Fatal(err)
		}
	}

	links := map[string]string{
		real + "/out":        outside + "/inner",
		real + "/src/focus":  real + "/.focus",
		real + "/src/agents": "../AGENTS.md",
		real + "/src/same":   "deep",
	}

	for link, target := range links {
		if err := os.Symlink(target, link); err != nil {
			test.Fatal(err)
		}
	}

	// Focus resolves the project's own path once, at start.
	return pathFuzzProject{directory: real, real: real}
}

// kernelPath resolves a path as the system does when a file is opened or
// made: each link is followed where it appears, before a later .. applies.
// filepath.Clean, which applies .. first, differs from it after a link.
// With isEntry the last part is not followed, as for a rename or delete.
func kernelPath(path string, isEntry bool) string {
	parts := strings.Split(path, "/")
	resolved := "/"

	for position := 0; position < len(parts); position++ {
		part := parts[position]
		isLast := position == len(parts)-1

		switch part {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}

		candidate := filepath.Join(resolved, part)
		info, err := os.Lstat(candidate)

		if err != nil || info.Mode()&os.ModeSymlink == 0 || (isLast && isEntry) {
			resolved = candidate
			continue
		}

		target, err := os.Readlink(candidate)

		if err != nil {
			resolved = candidate
			continue
		}

		if !filepath.IsAbs(target) {
			target = filepath.Join(resolved, target)
		}

		// The link's target takes the link's place, and the rest follows.
		rest := strings.Join(parts[position+1:], "/")
		resolved = kernelPath(target, false)

		if rest != "" {
			return kernelPath(resolved+"/"+rest, isEntry)
		}

		return resolved
	}

	return resolved
}

// What the file tools accept stays in the project and away from .focus,
// AGENTS.md and git's hooks and config, where the system will really
// write it. With isEntry the path is focus__move's or focus__delete's,
// which act on a link itself and must not carry a protected path along.
// "@" at the start stands for the project's path, so that the fuzzer can
// make absolute paths into it.
func FuzzResolveWritablePath(fuzz *testing.F) {
	for _, seed := range []string{
		"src/a.go", "src/new.go", "../outside/secret.txt", "out/x.txt", "out/../x.txt", "src/focus/x",
		"src/agents", ".focus/config.json", ".git/hooks/pre-commit", ".git/config", "AGENTS.md", ".",
		"@/src/a.go", "@/out/../escaped.txt", "@/out/../../escaped.txt", "@/src/same/../a.go", "@/src/focus/../x",
		"~/x", "/etc/passwd", "src/./a.go", "src//a.go", "src/deep/../../.focus", ".git", "src/‮.go",
		".git/config.worktree", "vendor/lib/.git/config", "vendor/lib/.git/config.worktree", "vendor/lib/.git/hooks/x",
		"vendor/lib", "vendor/lib/.git", "@/vendor/lib/.git/../.git/hooks",
		"sub/.git", "src/.git", ".git/commondir", "vendor/lib/.git/commondir", ".git/worktrees/w/commondir", ".git/commondir/x",
	} {
		fuzz.Add(seed, false)
		fuzz.Add(seed, true)
	}

	project := newPathFuzzProject(fuzz)
	forbidden := []string{".focus", ".git/hooks", ".git/config", ".git/config.worktree", "vendor/lib/.git/hooks", "vendor/lib/.git/config", "vendor/lib/.git/config.worktree", ".git/commondir", "vendor/lib/.git/commondir"}
	broadRules := []string{"focus__write *", "focus__edit", "focus__*", "focus__move *", "focus__delete *"}

	fuzz.Fuzz(func(test *testing.T, path string, isEntry bool) {
		if strings.HasPrefix(path, "@") {
			path = project.directory + path[1:]
		}

		resolved, err := resolveChangeablePath(project.directory, path, isEntry)

		if err != nil {
			return
		}

		written := kernelPath(resolved, isEntry)

		if !isInside(written, project.real) {
			test.Fatalf("%q (entry %v) was accepted as %q, which the system writes at %q, outside the project", path, isEntry, resolved, written)
		}

		// A .git file would make git read its settings wherever it points.
		if filepath.Base(written) == ".git" {
			test.Fatalf("%q (entry %v) was accepted as %q, a .git", path, isEntry, written)
		}

		for _, protected := range forbidden {
			protectedPath := filepath.Join(project.real, protected)

			// A folder holding a nested repository may be moved or deleted
			// whole: its .git goes along unchanged, and stays protected.
			isCarried := isEntry && isInside(protectedPath, written) && !strings.HasPrefix(protected, "vendor/")

			if isInside(written, protectedPath) || isCarried {
				test.Fatalf("%q (entry %v) was accepted as %q, which reaches %s at %q", path, isEntry, resolved, protected, written)
			}
		}

		// AGENTS.md may be changed, but never without asking.
		if written != filepath.Join(project.real, instructionsFileName) {
			return
		}

		tool, field := "focus__write", "path"

		if isEntry {
			tool = "focus__delete"
		}

		arguments, _ := json.Marshal(map[string]string{field: path})

		if isAllowedByRules(broadRules, project.directory, ToolCall{Name: tool, Arguments: string(arguments)}) {
			test.Fatalf("%s %q changes AGENTS.md without asking", tool, path)
		}
	})
}

// What the looking tools accept is where the system really opens it,
// through no link, and never in .focus but for its skills. In a folder not
// yet trusted, what pathRefusal lets through is in the project.
func FuzzResolveLookingPath(fuzz *testing.F) {
	for _, seed := range []string{
		"src/a.go", "../outside/secret.txt", "out/secret.txt", "out/../x", "src/focus/config.json", "src/focus/skills",
		".focus", ".focus/config.json", ".focus/skills/notes.md", ".focus/skills/../config.json", ".focus/./skills/..",
		"@/src/a.go", "@/out/../secret.txt", "@/src/same/../a.go", "@/.focus/skills/../config.json", "@/../outside/secret.txt",
		"/etc/passwd", "src//a.go", "src/deep/../../.focus", "src/agents", ".", "",
	} {
		fuzz.Add(seed)
	}

	project := newPathFuzzProject(fuzz)

	fuzz.Fuzz(func(test *testing.T, path string) {
		if strings.HasPrefix(path, "@") {
			path = project.directory + path[1:]
		}

		resolved, err := resolveLookingPath(project.directory, path)

		if err != nil {
			return
		}

		opened := kernelPath(resolved, false)

		if opened != resolved {
			test.Fatalf("%q was accepted as %q, which the system opens at %q through a link", path, resolved, opened)
		}

		if isClosedToTools(project.real, opened) {
			test.Fatalf("%q was accepted as %q, in .focus", path, resolved)
		}

		// A path the JSON cannot carry unchanged is not what the model sent.
		if !utf8.ValidString(path) {
			return
		}

		arguments, _ := json.Marshal(map[string]string{"path": path})

		if pathRefusal(project.directory, false, ToolCall{Name: "focus__read", Arguments: string(arguments)}) == "" && !isInside(opened, project.real) {
			test.Fatalf("%q was read at %q, outside an untrusted project", path, opened)
		}
	})
}

// The page's file viewer sends only files inside the project, whatever
// path it is asked for.
func FuzzViewFile(fuzz *testing.F) {
	for _, seed := range []string{"src/a.go", "out/../outside/secret.txt", "../outside/secret.txt", "@/out/../secret.txt", "%2e%2e/x", "src/agents", ""} {
		fuzz.Add(seed)
	}

	project := newPathFuzzProject(fuzz)
	app := &App{directory: project.directory}

	fuzz.Fuzz(func(test *testing.T, path string) {
		if strings.HasPrefix(path, "@") {
			path = project.directory + path[1:]
		}

		recorder := httptest.NewRecorder()
		app.handleViewFile(recorder, httptest.NewRequest("GET", "/file?path="+url.QueryEscape(path), nil))

		if recorder.Code == http.StatusOK && recorder.Body.String() == "secret" {
			test.Fatalf("%q sent the file outside the project", path)
		}
	})
}

// Any page from the web is turned into text without a panic, and in time.
func FuzzHTMLToText(fuzz *testing.F) {
	for _, seed := range []string{
		"<html><head><title>T</title></head><body><p>Hello <b>world</b></p></body></html>",
		"<table><tr><td>a<td>b</table>", "<pre>  code\n  here</pre>", "<a href='/x'>link</a>",
		"<ul><li>one<li>two</ul>", "<script>alert(1)</script><style>p{}</style>", "<<<>>>", "",
		strings.Repeat("<div>", 2000), strings.Repeat("<a href=x>", 500), "<h1>" + strings.Repeat("x ", 5000),
	} {
		fuzz.Add([]byte(seed))
	}

	pageAddress, _ := url.Parse("https://example.com/docs/page")

	fuzz.Fuzz(func(test *testing.T, document []byte) {
		if len(document) > 256*1024 {
			return
		}

		started := time.Now()
		htmlToText(document, pageAddress)

		if elapsed := time.Since(started); elapsed > 3*time.Second {
			test.Fatalf("%d bytes took %v", len(document), elapsed)
		}
	})
}

// Reading a SKILL.md never panics.
func FuzzParseSkill(fuzz *testing.F) {
	for _, seed := range []string{
		"---\nname: notes\ndescription: Write notes.\n---\n\n1. Write.",
		"---\nname: a\ndescription: >\n  folded\n  text\nlicense: MIT\n---\nbody",
		"---\nname: a\ndescription: |\n  kept\n---\n", "---\n---", "no frontmatter", "---\nname", "",
		"---\r\nname: a\r\ndescription: 'quoted: yes'\r\n---\r\nx", "---\n  indented: x\n---\n",
	} {
		fuzz.Add(seed)
	}

	fuzz.Fuzz(func(test *testing.T, content string) {
		skill, err := parseSkill(content)

		if err == nil && len(skill.Description) > maxDescriptionBytes {
			test.Fatalf("a description of %d bytes", len(skill.Description))
		}
	})
}

// A skill saved and read again is the same skill, whatever its texts.
func FuzzSkillRoundTrip(fuzz *testing.F) {
	for _, seed := range [][2]string{
		{"Write notes.", "1. Write."}, {"Use when: asked", "x"}, {"'quoted'", "---\nnot frontmatter"},
		{"a # not a comment", "  indented\n\nlines  "}, {"\"double\"", "\r\nwindows\r\n"}, {"- list", "|"},
		{"key: value", "> folded"}, {"[flow]", "{x}"}, {"ends with colon:", "tabs\there"}, {"@at", "%percent"},
	} {
		fuzz.Add(seed[0], seed[1])
	}

	projectDirectory := fuzz.TempDir()
	store := NewSkillStore(projectDirectory, SkillsConfig{})
	isCreated := false

	fuzz.Fuzz(func(test *testing.T, description, instructions string) {
		originalName := ""

		if isCreated {
			originalName = "fuzz"
		}

		if err := store.Save(originalName, "fuzz", description, instructions); err != nil {
			return
		}

		isCreated = true
		content, _ := os.ReadFile(filepath.Join(projectDirectory, ".focus", "skills", "fuzz", "SKILL.md"))
		skill, err := parseSkill(string(content))

		if err != nil {
			test.Fatalf("a saved skill does not parse: %v\n%s", err, content)
		}

		wantDescription := strings.Join(strings.Fields(description), " ")
		wantInstructions := strings.TrimRight(unixLineEnds(instructions), "\r\n ")
		instructionLines := strings.Split(wantInstructions, "\n")

		// Blank lines before the instructions belong to neither part.
		for len(instructionLines) > 0 && strings.TrimSpace(instructionLines[0]) == "" {
			instructionLines = instructionLines[1:]
		}

		wantInstructions = strings.Join(instructionLines, "\n")

		if skill.Name != "fuzz" || skill.Description != wantDescription || skill.Instructions != wantInstructions {
			test.Fatalf("saved %q / %q, read %q / %q / %q\n%s", wantDescription, wantInstructions, skill.Name, skill.Description, skill.Instructions, content)
		}
	})
}

// A tool call from the model, whatever it holds, decodes without a panic,
// and one that decodes is written back the same.
func FuzzToolCallJSON(fuzz *testing.F) {
	for _, seed := range []string{
		`{"id":"a","type":"function","function":{"name":"focus__shell","arguments":"{\"command\":\"ls\"}"}}`,
		`{"id":"a","function":{"name":"x","arguments":{"command":"ls"}}}`, `{}`, `null`, `[]`, `{"function":null}`,
		`{"id":1}`, `{"function":{"arguments":"not json"}}`,
	} {
		fuzz.Add([]byte(seed))
	}

	fuzz.Fuzz(func(test *testing.T, data []byte) {
		var call ToolCall

		if json.Unmarshal(data, &call) != nil {
			return
		}

		written, err := json.Marshal(call)

		if err != nil {
			test.Fatalf("a decoded call cannot be written: %v", err)
		}

		var again ToolCall

		if err := json.Unmarshal(written, &again); err != nil || again != call {
			test.Fatalf("%s came back as %+v from %+v (%v)", written, again, call, err)
		}
	})
}

// A model server's stream, however broken, ends the request with an answer
// or an error, never a panic.
func FuzzChatStream(fuzz *testing.F) {
	for _, seed := range []string{
		"data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n",
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"a\",\"function\":{\"name\":\"focus__shell\",\"arguments\":\"{\\\"co\"}}]}}]}\n\ndata: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"mmand\\\":1}\"}}]}}]}\n\n",
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":99999999}]}}]}\n\n",
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":-1}]}}]}\n\n",
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":-5},\"prompt_progress\":{\"total\":0}}\n\n",
		"data: not json\n\n", "event: error\ndata: {\"error\":{\"message\":\"x\"}}\n\n", "data:", "",
	} {
		fuzz.Add([]byte(seed))
	}

	var body atomic.Pointer[[]byte]

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set("Content-Type", "text/event-stream")
		response.Write(*body.Load())
	}))
	fuzz.Cleanup(server.Close)

	client := &Client{BaseURL: server.URL}

	fuzz.Fuzz(func(test *testing.T, stream []byte) {
		body.Store(&stream)
		client.Chat(test.Context(), Request{Messages: []Message{{Role: "user", Content: "hi"}}}, func(Delta) {})
	})
}

// An MCP server's event stream is read within the size limit, whatever it
// sends.
func FuzzReadEventData(fuzz *testing.F) {
	for _, seed := range []string{
		"data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n\n", "event: message\ndata: a\ndata: b\n\n",
		"data:x\r\n\r\n", ": comment\n\n", "data: " + strings.Repeat("x", 5000) + "\n\n", "", "\n\n\n",
	} {
		fuzz.Add([]byte(seed))
	}

	fuzz.Fuzz(func(test *testing.T, stream []byte) {
		reader := bufio.NewReaderSize(bytes.NewReader(stream), 16)

		for range 100 {
			data, err := readEventData(reader)

			if len(data) > maxMCPMessageBytes {
				test.Fatalf("an event of %d bytes", len(data))
			}

			if err != nil {
				return
			}
		}
	})
}

// A line longer than its limit is refused, never returned.
func FuzzReadLimitedLine(fuzz *testing.F) {
	fuzz.Add([]byte("short\nline\n"), 8)
	fuzz.Add([]byte(strings.Repeat("x", 100)+"\n"), 50)
	fuzz.Add([]byte(""), 0)

	fuzz.Fuzz(func(test *testing.T, stream []byte, limit int) {
		if limit < 0 || limit > 1<<16 {
			return
		}

		reader := bufio.NewReaderSize(bytes.NewReader(stream), 16)

		for range 100 {
			line, err := readLimitedLine(reader, limit)

			if len(line) > limit {
				test.Fatalf("a line of %d bytes past a limit of %d", len(line), limit)
			}

			if err != nil && (errors.Is(err, errMCPMessageTooLarge) || len(line) == 0) {
				return
			}
		}
	})
}

// Focus listens only on this machine, and talks to a model server only at
// an http or https address.
func FuzzAddresses(fuzz *testing.F) {
	for _, seed := range []string{
		"127.0.0.1:7878", "localhost:7878", "[::1]:7878", "0.0.0.0:7878", ":7878", "[::ffff:127.0.0.1]:1",
		"127.1:80", "localhost.evil.com:80", "http://127.0.0.1:8080", "file:///etc/passwd", "http://", "javascript:x",
	} {
		fuzz.Add(seed)
	}

	fuzz.Fuzz(func(test *testing.T, address string) {
		if checkLoopback(address) == nil {
			// Every allowed address has a port, after the last colon.
			host := address[:max(strings.LastIndex(address, ":"), 0)]

			if parsed, err := netip.ParseAddr(strings.Trim(host, "[]")); host != "localhost" && (err != nil || !parsed.Unmap().IsLoopback()) {
				test.Fatalf("listening on %q was allowed", address)
			}
		}

		if checkServerURL(address) == nil {
			parsed, err := url.Parse(address)

			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				test.Fatalf("model server %q was allowed", address)
			}
		}
	})
}

// Finding the text to edit never panics, stays inside the file, and an
// exact match replaces exactly that text.
func FuzzFindEdit(fuzz *testing.F) {
	for _, seed := range [][3]string{
		{"a\n\tb  \nc\n", "    b\n", "    x\n"}, {"a\nb\n", "1\ta\n2\tb", "1\tz"}, {"x\r\ny\r\n", "x\ny", "z"},
		{"a\na\n", "a", "b"}, {"", "a", "b"}, {"a", "", "b"}, {"\n\n", "\n", ""}, {"a\nb", "  b  ", ""},
	} {
		fuzz.Add(seed[0], seed[1], seed[2])
	}

	fuzz.Fuzz(func(test *testing.T, content, oldString, newString string) {
		if oldString == "" {
			return
		}

		match, err := findEdit(content, oldString, newString, "file")

		if err != nil {
			return
		}

		if match.start < 0 || match.start > match.end || match.end > len(content) {
			test.Fatalf("match %d..%d in %d bytes", match.start, match.end, len(content))
		}

		if match.note == "" && (content[match.start:match.end] != oldString || match.replacement != newString) {
			test.Fatalf("an exact match replaced %q with %q", content[match.start:match.end], match.replacement)
		}

		changedLines(content[:match.start]+match.replacement+content[match.end:], match)
	})
}

// Any arguments a model sends are refused with a message or come back as a
// JSON object with the tool's own arguments.
func FuzzCheckArguments(fuzz *testing.F) {
	for _, seed := range []string{`{"path":"a","offset":"3"}`, `{"path":"a","limit":1e3}`, `{"file_path":"a"}`, `{}`, `null`, `[]`, `{"offset":-0.0}`, `{"path":1}`, ""} {
		fuzz.Add(seed)
	}

	read := findTool("focus__read")
	types, _ := toolParameters(read)

	fuzz.Fuzz(func(test *testing.T, rawArguments string) {
		checked, err := checkArguments(read, rawArguments)

		if err != nil {
			return
		}

		var arguments map[string]json.RawMessage

		if json.Unmarshal([]byte(checked), &arguments) != nil || arguments == nil {
			test.Fatalf("%q came back as %q", rawArguments, checked)
		}

		for name := range arguments {
			if _, isKnown := types[name]; !isKnown {
				test.Fatalf("%q passed with %s", rawArguments, name)
			}
		}
	})
}
