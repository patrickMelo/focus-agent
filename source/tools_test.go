package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func callTool(test *testing.T, directory, toolName string, arguments map[string]any) string {
	test.Helper()

	rawArguments, err := json.Marshal(arguments)

	if err != nil {
		test.Fatal(err)
	}

	return runTool(context.Background(), directory, ToolCall{Name: toolName, Arguments: string(rawArguments)})
}

func writeTestFile(test *testing.T, directory, fileName, content string) {
	test.Helper()

	if err := os.WriteFile(filepath.Join(directory, fileName), []byte(content), 0o644); err != nil {
		test.Fatal(err)
	}
}

func readTestFile(test *testing.T, directory, fileName string) string {
	test.Helper()

	data, err := os.ReadFile(filepath.Join(directory, fileName))

	if err != nil {
		test.Fatal(err)
	}

	return string(data)
}

func TestSchemasAreValidJSON(test *testing.T) {
	for _, tool := range tools {
		var schema struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}

		if err := json.Unmarshal(tool.Schema, &schema); err != nil {
			test.Errorf("%s: %v", tool.Name, err)
		}

		if schema.Function.Name != tool.Name {
			test.Errorf("schema name %q does not match tool name %q", schema.Function.Name, tool.Name)
		}
	}
}

func TestEdit(test *testing.T) {
	const original = "one\ntwo\ntwo\nthree\n"

	testCases := []struct {
		name        string
		oldString   string
		newString   string
		wantResult  string
		wantContent string
	}{
		{"success", "three", "four", "Edited f.txt.", "one\ntwo\ntwo\nfour\n"},
		{"not found", "five", "six", "was not found", original},
		{"several matches", "two", "2", "appears 2 times", original},
		{"empty old_string", "", "x", "old_string is empty", original},
		{"identical", "one", "one", "identical", original},
	}

	for _, testCase := range testCases {
		test.Run(testCase.name, func(test *testing.T) {
			directory := test.TempDir()
			writeTestFile(test, directory, "f.txt", original)

			result := callTool(test, directory, "focus__edit", map[string]any{
				"path":       "f.txt",
				"old_string": testCase.oldString,
				"new_string": testCase.newString,
			})

			if !strings.Contains(result, testCase.wantResult) {
				test.Errorf("result %q does not contain %q", result, testCase.wantResult)
			}

			if content := readTestFile(test, directory, "f.txt"); content != testCase.wantContent {
				test.Errorf("content %q, want %q", content, testCase.wantContent)
			}
		})
	}
}

func TestEditMissingFile(test *testing.T) {
	result := callTool(test, test.TempDir(), "focus__edit", map[string]any{"path": "nope.txt", "old_string": "a", "new_string": "b"})

	if !strings.Contains(result, "does not exist") {
		test.Errorf("result %q", result)
	}
}

func TestWrite(test *testing.T) {
	directory := test.TempDir()
	result := callTool(test, directory, "focus__write", map[string]any{"path": "a/b/c.txt", "content": "hello"})

	if result != "Created a/b/c.txt, 1 line." {
		test.Errorf("result %q", result)
	}

	if content := readTestFile(test, directory, "a/b/c.txt"); content != "hello" {
		test.Errorf("content %q", content)
	}
}

func TestRead(test *testing.T) {
	directory := test.TempDir()
	writeTestFile(test, directory, "f.txt", "a\nb\nc\nd\n")
	writeTestFile(test, directory, "empty.txt", "")
	writeTestFile(test, directory, "binary", "a\x00b")

	testCases := []struct {
		name      string
		arguments map[string]any
		want      string
	}{
		{"whole file", map[string]any{"path": "f.txt"}, "1\ta\n2\tb\n3\tc\n4\td\n"},
		{"range", map[string]any{"path": "f.txt", "offset": 2, "limit": 2}, "2\tb\n3\tc\n[showing lines 2-3 of 4. To continue, focus__read with offset 4. Or find the part you need with focus__search, and read around it with offset and limit.]"},
		{"offset to end", map[string]any{"path": "f.txt", "offset": 4}, "4\td\n"},
		{"offset past end", map[string]any{"path": "f.txt", "offset": 9}, "Error: offset 9 is past the end of the file, which has 4 lines. Use a smaller offset."},
		{"empty", map[string]any{"path": "empty.txt"}, "[the file is empty]"},
		{"binary", map[string]any{"path": "binary"}, "Error: binary is a binary file and cannot be read as text. Look at it with focus__shell, using file or xxd."},
		{"directory", map[string]any{"path": "."}, "Error: . is a directory. List it with focus__list."},
	}

	for _, testCase := range testCases {
		test.Run(testCase.name, func(test *testing.T) {
			if result := callTool(test, directory, "focus__read", testCase.arguments); result != testCase.want {
				test.Errorf("got %q, want %q", result, testCase.want)
			}
		})
	}
}

func TestReadLargeFileStopsAtWholeLines(test *testing.T) {
	directory := test.TempDir()
	var content strings.Builder

	for lineNumber := 1; lineNumber <= 1000; lineNumber++ {
		fmt.Fprintf(&content, "this is line number %d of the file\n", lineNumber)
	}

	writeTestFile(test, directory, "big.txt", content.String())
	result := callTool(test, directory, "focus__read", map[string]any{"path": "big.txt"})

	if len(result) > outputLimit() {
		test.Errorf("result is %d bytes, over the cap of %d", len(result), outputLimit())
	}

	if strings.Contains(result, "bytes omitted") {
		test.Error("the middle of the file was cut out")
	}

	if !strings.HasPrefix(result, "1\tthis is line number 1 of the file\n") {
		test.Errorf("unexpected start: %q", result[:60])
	}

	var firstLine, lastLine, totalLines, nextOffset int
	closingNote := result[strings.LastIndex(result, "["):]
	_, err := fmt.Sscanf(closingNote, "[showing lines %d-%d of %d. To continue, focus__read with offset %d.", &firstLine, &lastLine, &totalLines, &nextOffset)

	if err != nil {
		test.Fatalf("closing note %q: %v", closingNote, err)
	}

	if firstLine != 1 || totalLines != 1000 || nextOffset != lastLine+1 {
		test.Errorf("closing note %q", closingNote)
	}

	continuation := callTool(test, directory, "focus__read", map[string]any{"path": "big.txt", "offset": nextOffset})
	wantStart := fmt.Sprintf("%d\tthis is line number %d of the file\n", nextOffset, nextOffset)

	if !strings.HasPrefix(continuation, wantStart) {
		test.Errorf("continuation starts with %q", continuation[:60])
	}
}

func TestShell(test *testing.T) {
	directory := test.TempDir()
	writeTestFile(test, directory, "marker.txt", "")

	testCases := []struct {
		name    string
		command string
		want    string
	}{
		{"output", "echo hello", "hello\n"},
		{"runs in the project directory", "ls", "marker.txt\n"},
		{"stderr and exit code", "echo oops >&2; exit 3", "oops\n\n[exit code 3]"},
		{"no output", "true", "[no output]"},
	}

	for _, testCase := range testCases {
		test.Run(testCase.name, func(test *testing.T) {
			if result := callTool(test, directory, "focus__shell", map[string]any{"command": testCase.command}); result != testCase.want {
				test.Errorf("got %q, want %q", result, testCase.want)
			}
		})
	}
}

func TestShellOutputIsCapped(test *testing.T) {
	result := callTool(test, test.TempDir(), "focus__shell", map[string]any{"command": "echo START; seq 1 100000; echo END"})

	if len(result) > outputLimit()+100 {
		test.Errorf("result is %d bytes", len(result))
	}

	if !strings.HasPrefix(result, "START\n") || !strings.HasSuffix(result, "END\n") || !strings.Contains(result, "bytes omitted") {
		test.Errorf("head, tail or marker missing: %q ... %q", result[:40], result[len(result)-40:])
	}

	// One marker, counting nearly all of seq's 588 KB.
	var omittedBytes int

	if strings.Count(result, "bytes omitted") != 1 {
		test.Errorf("the output was cut more than once: %d markers", strings.Count(result, "bytes omitted"))
	} else if _, err := fmt.Sscanf(result[strings.Index(result, "[... "):], "[... %d bytes omitted", &omittedBytes); err != nil || omittedBytes < 500_000 {
		test.Errorf("the marker counts %d bytes (%v)", omittedBytes, err)
	}
}

func TestShellTimeoutKillsProcessGroup(test *testing.T) {
	startTime := time.Now()
	result, err := runCommand(context.Background(), test.TempDir(), "echo before; sleep 30 & sleep 30", 200*time.Millisecond)

	if err != nil {
		test.Fatal(err)
	}

	if elapsed := time.Since(startTime); elapsed > 5*time.Second {
		test.Errorf("took %s", elapsed)
	}

	if !strings.HasPrefix(result, "before\n") || !strings.Contains(result, "[killed: no result after 200ms") {
		test.Errorf("result %q", result)
	}
}

func TestShellStoppedByUser(test *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)

	result, err := runCommand(ctx, test.TempDir(), "sleep 30", time.Minute)

	if err != nil {
		test.Fatal(err)
	}

	if result != "[stopped by the user]" {
		test.Errorf("result %q", result)
	}
}

// childPid waits for the process id a command wrote to child.pid. A pid
// that is not read whole must never reach kill: 0 would be the test's own
// process group.
func childPid(test *testing.T, directory string) int {
	test.Helper()
	deadline := time.Now().Add(5 * time.Second)

	for {
		pidText, err := os.ReadFile(filepath.Join(directory, "child.pid"))

		if pid, parseErr := strconv.Atoi(strings.TrimSpace(string(pidText))); err == nil && parseErr == nil && pid > 0 {
			return pid
		}

		if time.Now().After(deadline) {
			test.Fatalf("no pid in child.pid: %q, %v", pidText, err)
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// expectEnded fails, and ends the process, unless it ends within a few
// seconds.
func expectEnded(test *testing.T, pid int) {
	test.Helper()
	deadline := time.Now().Add(3 * time.Second)

	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			syscall.Kill(pid, syscall.SIGKILL)
			test.Fatalf("the background sleep %d still runs", pid)
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// Without a sandbox to end with it, stopping a command must still end what
// it left running in the background.
func TestShellStopEndsBackgroundChildren(test *testing.T) {
	directory := test.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	finished := make(chan struct{})

	go func() {
		runCommand(ctx, directory, "sleep 30 & echo $! > child.pid; wait", time.Minute)
		close(finished)
	}()

	backgroundPid := childPid(test, directory)
	cancel()
	<-finished

	expectEnded(test, backgroundPid)
}

// A command that ends leaves nothing running behind it.
func TestShellEndsBackgroundChildrenWhenDone(test *testing.T) {
	directory := test.TempDir()

	runCommand(context.Background(), directory, "sleep 30 & echo $! > child.pid", time.Minute)

	expectEnded(test, childPid(test, directory))
}

// Commands get the user's own environment.
func TestShellEnvironment(test *testing.T) {
	test.Setenv("FOCUS_TEST_VARIABLE", "kept")

	if result := callTool(test, test.TempDir(), "focus__shell", map[string]any{"command": "echo $FOCUS_TEST_VARIABLE"}); result != "kept\n" {
		test.Errorf("result %q", result)
	}
}

func TestRunToolErrors(test *testing.T) {
	directory := test.TempDir()
	ctx := context.Background()

	if result := runTool(ctx, directory, ToolCall{Name: "bash", Arguments: "{}"}); !strings.Contains(result, "no tool") {
		test.Errorf("unknown tool: %q", result)
	}

	if result := runTool(ctx, directory, ToolCall{Name: "focus__read", Arguments: "{not json"}); !strings.Contains(result, "not valid JSON") {
		test.Errorf("malformed arguments: %q", result)
	}

	if result := runTool(ctx, directory, ToolCall{Name: "focus__read", Arguments: "{}"}); result != "Error: path is required." {
		test.Errorf("missing path: %q", result)
	}
}

func TestCheckLoopback(test *testing.T) {
	for address, isAllowed := range map[string]bool{
		"127.0.0.1:7878": true,
		"[::1]:7878":     true,
		"0.0.0.0:7878":   false,
		"192.168.1.5:80": false,
		":7878":          false,
		"localhost:7878": true,
		"nonsense":       false,
	} {
		if err := checkLoopback(address); (err == nil) != isAllowed {
			test.Errorf("checkLoopback(%q) = %v", address, err)
		}
	}
}

func TestReadApproval(test *testing.T) {
	projectDirectory := test.TempDir()
	outsideDirectory := test.TempDir()

	writeTestFile(test, projectDirectory, "inside.txt", "inside")
	writeTestFile(test, outsideDirectory, "secret.txt", "secret")

	if err := os.Symlink(filepath.Join(outsideDirectory, "secret.txt"), filepath.Join(projectDirectory, "link.txt")); err != nil {
		test.Fatal(err)
	}

	for path, isAsked := range map[string]bool{
		"inside.txt": false,
		filepath.Join(projectDirectory, "inside.txt"): false,
		"missing.txt": false,
		filepath.Join(outsideDirectory, "secret.txt"):           true,
		"../" + filepath.Base(outsideDirectory) + "/secret.txt": true,
		// A link is refused before asking, not asked about.
		"link.txt": false,
	} {
		if needsApproval(projectDirectory, pathCall("focus__read", path)) != isAsked {
			test.Errorf("reading %s: asked %v", path, !isAsked)
		}
	}

	if refusal := pathRefusal(projectDirectory, true, pathCall("focus__read", "link.txt")); !strings.HasPrefix(refusal, "Error:") {
		test.Errorf("a read through a link was not refused: %q", refusal)
	}

	// An untrusted folder looks only at its own files, and asks nothing.
	outsideRead := pathCall("focus__read", filepath.Join(outsideDirectory, "secret.txt"))

	if refusal := pathRefusal(projectDirectory, false, outsideRead); !strings.Contains(refusal, "not trusted") {
		test.Errorf("untrusted read outside the project: %q", refusal)
	}

	if refusal := pathRefusal(projectDirectory, true, outsideRead); refusal != "" {
		test.Errorf("trusted read outside the project was refused: %q", refusal)
	}

	if refusal := pathRefusal(projectDirectory, false, ToolCall{Name: "focus__read", Arguments: `{"path":"inside.txt"}`}); refusal != "" {
		test.Errorf("untrusted read inside the project was refused: %q", refusal)
	}

	// A query leaves the machine.
	if !needsApproval(projectDirectory, ToolCall{Name: "focus__web_search", Arguments: `{"query":"x"}`}) {
		test.Error("a web search runs without asking")
	}

	if rule := suggestedRule(projectDirectory, ToolCall{Name: "focus__web_search", Arguments: `{"query":"x"}`}); rule != "focus__web_search" {
		test.Errorf("Always Allow on a web search adds %q, want every search allowed", rule)
	}
}

// A tool the model made up fails at once instead of waiting for approval,
// and the calls after it still run.
func TestUnknownToolDoesNotAsk(test *testing.T) {
	directory := test.TempDir()
	writeTestFile(test, directory, "notes.md", "notes")

	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	// With a manager, as Focus runs, a name no server has asks approval.
	mcpServers = NewMCPManager(context.Background(), directory, nil)
	defer func() { mcpServers = nil }()

	var events []Event
	agent := NewAgent(nil, directory, "base prompt", session, nil, func(event Event) { events = append(events, event) })
	agent.isTrusted = true

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	calls := []ToolCall{
		{ID: "call1", Name: "read", Arguments: `{"path":"notes.md"}`},
		{ID: "call2", Name: "focus__read", Arguments: `{"path":"notes.md"}`},
	}

	if !agent.runTools(ctx, calls, "") {
		test.Fatal("the turn ended")
	}

	var results []string

	for _, event := range events {
		if event.Type == "approval_request" {
			test.Errorf("asked to approve %s", event.Tool)
		}

		if event.Type == "tool_result" {
			results = append(results, event.Text)
		}
	}

	if len(results) != 2 || !strings.Contains(results[0], `no tool "read". Did you mean focus__read?`) || !strings.Contains(results[1], "notes") {
		test.Errorf("results %q", results)
	}
}

// The Tools page shows what the server sends of each tool, so each needs
// both texts.
func TestToolsHavePageTexts(test *testing.T) {
	event := (&Agent{}).ToolsEvent()

	if len(event.BuiltInTools) != len(tools) {
		test.Fatalf("%d tools sent, %d defined", len(event.BuiltInTools), len(tools))
	}

	for _, tool := range event.BuiltInTools {
		if tool.Summary == "" || tool.Approval == "" {
			test.Errorf("%s has no Summary or Approval for the Tools page", tool.Name)
		}
	}
}

// A small model's near misses still edit the one place they mean, and the
// result shows the lines as they are now.
func TestEditNearMisses(test *testing.T) {
	original := "package main\n\nfunc main() {\n\tif ready {\n\t\tstart()  \n\t}\n}\n"

	cases := []struct {
		name, oldString, newString, want, note string
	}{
		{"exact", "\t\tstart()  ", "\t\tbegin()", "package main\n\nfunc main() {\n\tif ready {\n\t\tbegin()\n\t}\n}\n", ""},
		{"line numbers", "4\t\tif ready {\n5\t\t\tstart()  ", "4\t\tif ready {\n5\t\t\tbegin()", "package main\n\nfunc main() {\n\tif ready {\n\t\tbegin()\n\t}\n}\n", "line numbers"},
		{"spaces for tabs", "    if ready {\n        start()\n    }", "    if ready {\n        begin()\n        log()\n    }", "package main\n\nfunc main() {\n\tif ready {\n\t\tbegin()\n\t\tlog()\n\t}\n}\n", "whitespace"},
		{"removed lines", "    if ready {\n        start()\n    }\n", "", "package main\n\nfunc main() {\n}\n", "whitespace"},
		{"blank line", "  start()\n}", "  begin()\n\n  log()\n}", "package main\n\nfunc main() {\n\tif ready {\n\t\tbegin()\n\n\t\tlog()\n\t}\n}\n", "whitespace"},
		{"line numbers and a new line", "4\t\tif ready {\n5\t\t\tstart()  ", "4\t\tif ready {\n\t\tbegin()\n5\t\t\tstart()  ", "package main\n\nfunc main() {\n\tif ready {\n\t\tbegin()\n\t\tstart()  \n\t}\n}\n", "line numbers"},
	}

	for _, testCase := range cases {
		directory := test.TempDir()
		writeTestFile(test, directory, "main.go", original)
		result := callTool(test, directory, "focus__edit", map[string]any{"path": "main.go", "old_string": testCase.oldString, "new_string": testCase.newString})

		if content := readTestFile(test, directory, "main.go"); content != testCase.want {
			test.Errorf("%s: %q\nresult: %s", testCase.name, content, result)
			continue
		}

		if !strings.Contains(result, "now reads:") || (testCase.note != "" && !strings.Contains(result, testCase.note)) {
			test.Errorf("%s: result %q", testCase.name, result)
		}
	}

	directory := test.TempDir()
	writeTestFile(test, directory, "main.go", original)
	result := callTool(test, directory, "focus__edit", map[string]any{"path": "main.go", "old_string": "if ready && set {", "new_string": "x"})

	if !strings.Contains(result, "closest lines") || !strings.Contains(result, "4\t\tif ready {") {
		test.Errorf("a miss does not point at the closest lines: %q", result)
	}

	writeTestFile(test, directory, "twice.go", "\tx := 1\n  x := 1\n")
	result = callTool(test, directory, "focus__edit", map[string]any{"path": "twice.go", "old_string": "x := 1 ", "new_string": "x := 2"})

	if !strings.Contains(result, "appears 2 times") {
		test.Errorf("two loose matches: %q", result)
	}

	if content := readTestFile(test, directory, "twice.go"); content != "\tx := 1\n  x := 1\n" {
		test.Errorf("an ambiguous edit changed the file: %q", content)
	}
}

// The loose matches keep the file as it was around the match.
func TestEditLooseMatchEdges(test *testing.T) {
	cases := []struct {
		name, content, oldString, newString, want string
	}{
		{"blank line before", "a\n\n  b\n", "\n    b", "\n    c", "a\n\n  c\n"},
		{"blank lines after", "a\n  b\n\nz\n", "    b\n\n", "    c\n\n", "a\n  c\n\nz\n"},
		{"numbered data", "1\tapple\n2\tbanana\n", "1\tapple \n2\tbanana", "1\tpear\n2\tbanana", "1\tpear\n2\tbanana\n"},
	}

	for _, testCase := range cases {
		match, err := findEdit(testCase.content, testCase.oldString, testCase.newString, "file")

		if err != nil {
			test.Errorf("%s: %v", testCase.name, err)
			continue
		}

		if got := testCase.content[:match.start] + match.replacement + testCase.content[match.end:]; got != testCase.want {
			test.Errorf("%s: %q, want %q", testCase.name, got, testCase.want)
		}
	}

	// Line numbers alone are no text to find.
	for _, content := range []string{"a\nb\n", ""} {
		if _, err := findEdit(content, "12\t", "x", "file"); err == nil || !strings.Contains(err.Error(), "not found") {
			test.Errorf("only line numbers in %q: %v", content, err)
		}
	}
}

// Matches that overlap are several matches, not one to replace.
func TestEditOverlappingMatches(test *testing.T) {
	directory := test.TempDir()
	writeTestFile(test, directory, "main.go", "}\n}\n}\n")
	result := callTool(test, directory, "focus__edit", map[string]any{"path": "main.go", "old_string": "}\n}\n", "new_string": "}\n"})

	if !strings.Contains(result, "appears 2 times") || readTestFile(test, directory, "main.go") != "}\n}\n}\n" {
		test.Errorf("overlapping matches: %q", result)
	}
}
