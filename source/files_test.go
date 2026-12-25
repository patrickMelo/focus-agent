package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestList(test *testing.T) {
	directory := test.TempDir()

	os.MkdirAll(filepath.Join(directory, "source", "web"), 0o755)
	os.MkdirAll(filepath.Join(directory, ".git", "objects"), 0o755)
	writeTestFile(test, directory, "README.md", strings.Repeat("x", 2048))
	writeTestFile(test, directory, "source/main.go", "package main\n")

	result := callTool(test, directory, "focus__list", map[string]any{})

	if !strings.Contains(result, "source/\n") || !strings.Contains(result, "README.md  2.0 KB") || strings.Contains(result, "main.go") {
		test.Errorf("focus__list of the root:\n%s", result)
	}

	// Folders come before files.
	if strings.Index(result, "source/") > strings.Index(result, "README.md") {
		test.Errorf("files before folders:\n%s", result)
	}

	deep := callTool(test, directory, "focus__list", map[string]any{"depth": 3})

	if !strings.Contains(deep, "\n  web/") || !strings.Contains(deep, "  main.go") || strings.Contains(deep, "objects") {
		test.Errorf("focus__list with depth 3:\n%s", deep)
	}

	if result := callTool(test, directory, "focus__list", map[string]any{"path": "README.md"}); !strings.Contains(result, "is a file") {
		test.Errorf("listing a file: %s", result)
	}
}

func TestSearchFiles(test *testing.T) {
	directory := test.TempDir()

	os.MkdirAll(filepath.Join(directory, "source"), 0o755)
	os.MkdirAll(filepath.Join(directory, "node_modules"), 0o755)
	writeTestFile(test, directory, "source/main.go", "package main\n\nfunc main() {\n\tRun()\n}\n")
	writeTestFile(test, directory, "source/notes.md", "func main is the start\n")
	writeTestFile(test, directory, "node_modules/lib.go", "func main() {}\n")
	writeTestFile(test, directory, "image.bin", "func main\x00\x01")

	result := callTool(test, directory, "focus__search", map[string]any{"pattern": `func main\(`})

	// The binary file is not searched, and the model is told so.
	if result != "source/main.go:3: func main() {\n[note: not looked at: 1 binary file.]" {
		test.Errorf("search: %q", result)
	}

	if result := callTool(test, directory, "focus__search", map[string]any{"pattern": "(?i)FUNC MAIN", "glob": "*.md"}); result != "source/notes.md:1: func main is the start" {
		test.Errorf("focus__search with case and glob: %q", result)
	}

	// A glob is matched against names, so a folder in it would find nothing.
	if result := callTool(test, directory, "focus__search", map[string]any{"pattern": "func", "glob": "**/*.go"}); !strings.Contains(result, "Put the folder in path") {
		test.Errorf("a glob with a folder: %q", result)
	}

	if result := callTool(test, directory, "focus__search", map[string]any{"pattern": "nothing here"}); !strings.HasPrefix(result, "No matches.") {
		test.Errorf("focus__search without matches: %q", result)
	}

	if result := callTool(test, directory, "focus__search", map[string]any{"pattern": "func ("}); !strings.Contains(result, "not a valid regular expression") {
		test.Errorf("a broken pattern: %q", result)
	}

	var many strings.Builder

	for range maxSearchMatches + 10 {
		many.WriteString("match\n")
	}

	writeTestFile(test, directory, "many.txt", many.String())

	if result := callTool(test, directory, "focus__search", map[string]any{"pattern": "match", "glob": "many.txt"}); !strings.Contains(result, fmt.Sprintf("the matches after the first %d", maxSearchMatches)) {
		test.Errorf("many matches end with: %q", result[max(0, len(result)-80):])
	}
}

func TestMoveDelete(test *testing.T) {
	directory := test.TempDir()

	writeTestFile(test, directory, "notes.md", "notes")

	if result := callTool(test, directory, "focus__move", map[string]any{"from": "notes.md", "to": "docs/new/notes.md"}); result != "Moved notes.md to docs/new/notes.md." {
		test.Errorf("move: %s", result)
	}

	writeTestFile(test, directory, "other.md", "other")

	if result := callTool(test, directory, "focus__move", map[string]any{"from": "other.md", "to": "docs/new/notes.md"}); !strings.Contains(result, "already exists") {
		test.Errorf("a move over a file: %s", result)
	}

	if result := callTool(test, directory, "focus__move", map[string]any{"from": "other.md", "to": "../outside.md"}); !strings.Contains(result, "outside the project") {
		test.Errorf("a move out of the project: %s", result)
	}

	// Moving a folder into itself leaves no new folders inside it.
	if result := callTool(test, directory, "focus__move", map[string]any{"from": "docs", "to": "docs/x/docs"}); !strings.Contains(result, "into itself") {
		test.Errorf("a move into itself: %s", result)
	}

	if _, err := os.Stat(filepath.Join(directory, "docs", "x")); err == nil {
		test.Error("a move into itself left docs/x behind")
	}

	result := callTool(test, directory, "focus__delete", map[string]any{"path": "docs"})

	if !strings.HasPrefix(result, "Deleted docs. A copy is in .focus/archive/deleted/") {
		test.Fatalf("delete: %s", result)
	}

	archived := strings.TrimSuffix(strings.TrimPrefix(result, "Deleted docs. A copy is in "), ".")

	if data, err := os.ReadFile(filepath.Join(directory, archived, "new", "notes.md")); err != nil || string(data) != "notes" {
		test.Errorf("the archived copy: %q, %v", data, err)
	}

	if _, err := os.Stat(filepath.Join(directory, "docs")); !os.IsNotExist(err) {
		test.Error("docs is still there")
	}

	if result := callTool(test, directory, "focus__delete", map[string]any{"path": ".focus/config.json"}); !strings.Contains(result, "belongs to Focus") {
		test.Errorf("deleting in .focus: %s", result)
	}
}

func TestFileToolApprovals(test *testing.T) {
	directory := test.TempDir()

	cases := []struct {
		call     ToolCall
		wantAsks bool
	}{
		{ToolCall{Name: "focus__list", Arguments: "{}"}, false},
		{ToolCall{Name: "focus__list", Arguments: `{"path":"/etc"}`}, true},
		{ToolCall{Name: "focus__search", Arguments: `{"pattern":"x"}`}, false},
		{ToolCall{Name: "focus__search", Arguments: `{"pattern":"x","path":"/home"}`}, true},
		{ToolCall{Name: "focus__move", Arguments: `{"from":"a","to":"b"}`}, true},
		{ToolCall{Name: "focus__delete", Arguments: `{"path":"a"}`}, true},
	}

	for _, testCase := range cases {
		if got := needsApproval(directory, testCase.call); got != testCase.wantAsks {
			test.Errorf("%s %s: asks %v, want %v", testCase.call.Name, testCase.call.Arguments, got, testCase.wantAsks)
		}
	}

	// A move rule covers both ends.
	rules := []string{"focus__move docs/*"}

	if !isAllowedByRules(rules, directory, ToolCall{Name: "focus__move", Arguments: `{"from":"docs/a.md","to":"docs/b.md"}`}) {
		test.Error("a move inside docs asks")
	}

	if isAllowedByRules(rules, directory, ToolCall{Name: "focus__move", Arguments: `{"from":"docs/a.md","to":"a.md"}`}) {
		test.Error("a move out of docs runs")
	}
}

func TestResolveWritablePath(test *testing.T) {
	projectDirectory := test.TempDir()
	outsideDirectory := test.TempDir()

	os.MkdirAll(filepath.Join(projectDirectory, "source"), 0o755)
	os.MkdirAll(filepath.Join(projectDirectory, focusDirectoryName), 0o755)
	os.Symlink(outsideDirectory, filepath.Join(projectDirectory, "link-out"))
	os.Symlink(filepath.Join(projectDirectory, "source"), filepath.Join(projectDirectory, "link-in"))

	// Links whose targets do not exist yet, and a loop: refused as any link.
	os.Symlink(filepath.Join(outsideDirectory, "missing.txt"), filepath.Join(projectDirectory, "dangling-out.md"))
	os.Symlink("../"+filepath.Base(outsideDirectory)+"/missing.txt", filepath.Join(projectDirectory, "dangling-relative.md"))
	os.Symlink(filepath.Join(projectDirectory, ".focus/prompts/prompt.md"), filepath.Join(projectDirectory, "dangling-focus.md"))
	os.Symlink(filepath.Join(projectDirectory, "source/new.go"), filepath.Join(projectDirectory, "dangling-in.go"))
	os.Symlink("loop-b", filepath.Join(projectDirectory, "loop-a"))
	os.Symlink("loop-a", filepath.Join(projectDirectory, "loop-b"))

	// A folder git would take for a bare repository, once it has a config.
	os.MkdirAll(filepath.Join(projectDirectory, "bare-looking"), 0o755)
	os.WriteFile(filepath.Join(projectDirectory, "bare-looking", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)

	testCases := []struct {
		path      string
		wantError string
	}{
		{"source/main.go", ""},
		{"dangling-in.go", "symbolic link"},
		{"dangling-out.md", "symbolic link"},
		{"dangling-relative.md", "symbolic link"},
		{"dangling-focus.md", "symbolic link"},
		{"loop-a", "symbolic link"},
		{"new/deep/file.txt", ""},
		{"link-in/main.go", "symbolic link"},
		{filepath.Join(projectDirectory, "source/main.go"), ""},
		{"../elsewhere.txt", "outside the project"},
		{"source/../../elsewhere.txt", "outside the project"},
		{filepath.Join(outsideDirectory, "notes.txt"), "outside the project"},
		{"link-out/notes.txt", "symbolic link"},
		{"link-out/new/notes.txt", "symbolic link"},
		{"/etc/hosts", "outside the project"},
		{".focus/session.jsonl", "belongs to Focus"},
		{".focus/config.json", "belongs to Focus"},
		{".git/hooks/pre-commit", "only be changed by the user"},
		{".git/config", "only be changed by the user"},
		{".git/modules/sub/hooks/pre-commit", "only be changed by the user"},
		{".git/modules/sub/config", "only be changed by the user"},
		{"vendor/lib/.git/hooks/post-checkout", "only be changed by the user"},
		{"vendor/lib/.git/config.worktree", "only be changed by the user"},
		{"sub/.git", "only be changed by the user"},
		{".git/commondir", "only be changed by the user"},
		{".git/worktrees/w/commondir", "only be changed by the user"},
		{".git/COMMIT_MESSAGE_DRAFT", ""},
		{"source/config", ""},
		{"bare/HEAD", "only be changed by the user"},
		{"HEAD", "only be changed by the user"},
		{"bare-looking/config", "only be changed by the user"},
		{"bare-looking/hooks/fsmonitor", "only be changed by the user"},
		{"bare-looking/notes.txt", ""},
		{"", "path is required"},
	}

	for _, testCase := range testCases {
		_, err := resolveWritablePath(projectDirectory, testCase.path)

		switch {
		case testCase.wantError == "" && err != nil:
			test.Errorf("%q was refused: %v", testCase.path, err)

		case testCase.wantError != "" && (err == nil || !strings.Contains(err.Error(), testCase.wantError)):
			test.Errorf("%q: error %v, want one with %q", testCase.path, err, testCase.wantError)
		}
	}

	// The tools themselves refuse too, and leave the file alone.
	result := runTool(context.Background(), projectDirectory, ToolCall{Name: "focus__write", Arguments: `{"path":"link-out/made.txt","content":"x"}`})

	if !strings.HasPrefix(result, "Error:") {
		test.Errorf("write outside the project: %q", result)
	}

	if _, err := os.Stat(filepath.Join(outsideDirectory, "made.txt")); err == nil {
		test.Errorf("the write tool created a file outside the project")
	}
}

// A path that is there but cannot be reached is not reported missing.
func TestUnreachablePathIsNotMissing(test *testing.T) {
	if os.Geteuid() == 0 {
		test.Skip("root reaches every folder")
	}

	directory := test.TempDir()

	os.MkdirAll(filepath.Join(directory, "locked", "inner"), 0o755)
	writeTestFile(test, directory, "locked/inner/notes.md", "notes")
	os.Chmod(filepath.Join(directory, "locked"), 0)
	test.Cleanup(func() { os.Chmod(filepath.Join(directory, "locked"), 0o755) })

	calls := []struct {
		tool      string
		arguments map[string]any
	}{
		{"focus__list", map[string]any{"path": "locked/inner"}},
		{"focus__search", map[string]any{"pattern": "notes", "path": "locked/inner"}},
		{"focus__move", map[string]any{"from": "locked/inner", "to": "elsewhere"}},
		{"focus__delete", map[string]any{"path": "locked/inner"}},
	}

	for _, call := range calls {
		if result := callTool(test, directory, call.tool, call.arguments); !strings.Contains(result, "could not be reached") {
			test.Errorf("%s %v: %q", call.tool, call.arguments, result)
		}
	}
}

// Moving or deleting a folder that holds a protected path would carry it
// along, so git's hooks could be swapped through a moved .git.
func TestMoveDeleteKeepProtectedPaths(test *testing.T) {
	directory := test.TempDir()

	os.MkdirAll(filepath.Join(directory, ".git", "hooks"), 0o755)
	os.MkdirAll(filepath.Join(directory, "vendor", "lib", ".git", "modules"), 0o755)
	os.MkdirAll(filepath.Join(directory, focusDirectoryName), 0o755)
	writeTestFile(test, directory, "notes.md", "notes")

	refusals := []struct {
		tool      string
		arguments map[string]any
	}{
		{"focus__move", map[string]any{"from": ".git", "to": "g"}},
		{"focus__move", map[string]any{"from": "notes.md", "to": ".git"}},
		{"focus__move", map[string]any{"from": ".", "to": "elsewhere"}},
		{"focus__delete", map[string]any{"path": ".git"}},
		{"focus__delete", map[string]any{"path": "."}},
		{"focus__move", map[string]any{"from": "notes.md", "to": "vendor/lib/.git/hooks/pre-commit"}},
		{"focus__move", map[string]any{"from": "vendor/lib/.git", "to": "old-git"}},
		{"focus__delete", map[string]any{"path": "vendor/lib/.git/modules"}},
		{"focus__move", map[string]any{"from": "notes.md", "to": "sub/.git"}},
	}

	for _, refusal := range refusals {
		if result := callTool(test, directory, refusal.tool, refusal.arguments); !strings.HasPrefix(result, "Error:") {
			test.Errorf("%s %v: %q", refusal.tool, refusal.arguments, result)
		}
	}

	if _, err := os.Stat(filepath.Join(directory, ".git", "hooks")); err != nil {
		test.Error(".git/hooks is gone")
	}
}

// A link that leads out of the project is itself in the project: moving or
// deleting it leaves its target alone.
func TestMoveDeleteLinkOut(test *testing.T) {
	directory := test.TempDir()
	outside := test.TempDir()

	writeTestFile(test, outside, "kept.txt", "kept")
	os.Symlink(outside, filepath.Join(directory, "vendor"))

	if result := callTool(test, directory, "focus__move", map[string]any{"from": "vendor", "to": "lib"}); result != "Moved vendor to lib." {
		test.Fatalf("move: %q", result)
	}

	if result := callTool(test, directory, "focus__delete", map[string]any{"path": "lib"}); !strings.HasPrefix(result, "Deleted lib.") {
		test.Fatalf("delete: %q", result)
	}

	if _, err := os.Stat(filepath.Join(outside, "kept.txt")); err != nil {
		test.Error("the link's target was touched")
	}

	// Writing through the link is still refused.
	os.Symlink(outside, filepath.Join(directory, "vendor"))

	if result := callTool(test, directory, "focus__write", map[string]any{"path": "vendor/new.txt", "content": "x"}); !strings.Contains(result, "symbolic link") {
		test.Errorf("write through the link: %q", result)
	}
}

// What the model deletes stays out of git, where .focus may be committed.
func TestDeletedFilesAreIgnored(test *testing.T) {
	directory := test.TempDir()

	writeTestFile(test, directory, ".env", "SECRET=1")
	callTool(test, directory, "focus__delete", map[string]any{"path": ".env"})

	if ignore := readTestFile(test, directory, filepath.Join(focusDirectoryName, archiveDirectory, deletedDirectory, ".gitignore")); ignore != "*\n" {
		test.Errorf("ignore file: %q", ignore)
	}
}

// A folder deeper down that cannot be read does not lose the whole list.
func TestListUnreadableFolder(test *testing.T) {
	if os.Getuid() == 0 {
		test.Skip("root reads every folder")
	}

	directory := test.TempDir()

	os.MkdirAll(filepath.Join(directory, "locked"), 0o755)
	os.MkdirAll(filepath.Join(directory, "open"), 0o755)
	writeTestFile(test, directory, "open/readme.md", "x")
	os.Chmod(filepath.Join(directory, "locked"), 0o000)
	defer os.Chmod(filepath.Join(directory, "locked"), 0o755)

	result := callTool(test, directory, "focus__list", map[string]any{"depth": 2})

	if !strings.Contains(result, "locked/\n  (cannot be read)\n") || !strings.Contains(result, "readme.md") {
		test.Errorf("result %q", result)
	}
}

// The tools that look stay out of .focus, which holds the sessions and
// config; a link to it is shown as a link and never followed. A skill's
// folder stays open.
func TestLookingToolsSkipFocus(test *testing.T) {
	directory := test.TempDir()

	writeTestFile(test, directory, "notes.txt", "needle")
	os.MkdirAll(filepath.Join(directory, ".focus", "skills", "deploy"), 0o755)
	writeTestFile(test, directory, ".focus/session.jsonl", "needle")
	writeTestFile(test, directory, ".focus/skills/deploy/steps.md", "needle")
	os.Symlink(filepath.Join(directory, ".focus"), filepath.Join(directory, "settings"))

	if listing := callTool(test, directory, "focus__list", map[string]any{"path": "."}); strings.Contains(listing, ".focus/\n") || strings.Contains(listing, "settings/") || !strings.Contains(listing, "not followed") {
		test.Errorf("list shows .focus:\n%s", listing)
	}

	if result := callTool(test, directory, "focus__read", map[string]any{"path": "settings/session.jsonl"}); !strings.Contains(result, "symbolic link") {
		test.Errorf("read through a link: %s", result)
	}

	for _, path := range []string{".focus", ".focus/session.jsonl", filepath.Join(directory, ".focus", "config.json")} {
		if result := callTool(test, directory, "focus__read", map[string]any{"path": path}); !strings.Contains(result, "closed to the tools") {
			test.Errorf("read %s: %s", path, result)
		}
	}

	if result := callTool(test, directory, "focus__search", map[string]any{"pattern": "needle", "path": ".focus"}); !strings.Contains(result, "closed to the tools") {
		test.Errorf("search in .focus: %s", result)
	}

	if result := callTool(test, directory, "focus__search", map[string]any{"pattern": "needle"}); strings.Contains(result, ".focus") {
		test.Errorf("search shows .focus: %s", result)
	}

	if result := callTool(test, directory, "focus__read", map[string]any{"path": ".focus/skills/deploy/steps.md"}); !strings.Contains(result, "needle") {
		test.Errorf("a skill's file: %s", result)
	}
}

// A file in the project whose name starts with two dots is still shown
// relative to it; only a path outside keeps its absolute form.
func TestDisplayPath(test *testing.T) {
	directory := test.TempDir()

	for path, want := range map[string]string{
		filepath.Join(directory, "..notes"):           "..notes",
		filepath.Join(directory, "source", "main.go"): filepath.Join("source", "main.go"),
		filepath.Join(directory, "..", "other.txt"):   filepath.Join(directory, "..", "other.txt"),
	} {
		if shown := displayPath(directory, path); shown != want {
			test.Errorf("displayPath(%q) = %q, want %q", path, shown, want)
		}
	}
}

// focus__read loads only a regular file it can hold: a named pipe would
// block the turn where Stop cannot end it, and a huge file would fill the
// memory.
func TestReadRefusesPipesAndHugeFiles(test *testing.T) {
	directory := test.TempDir()

	if err := syscall.Mkfifo(filepath.Join(directory, "pipe"), 0o644); err != nil {
		test.Fatal(err)
	}

	hugeFile, err := os.Create(filepath.Join(directory, "huge.log"))

	if err != nil {
		test.Fatal(err)
	}

	hugeFile.Truncate(maxReadFileBytes + 1)
	hugeFile.Close()

	done := make(chan string, 1)
	go func() { done <- callTool(test, directory, "focus__read", map[string]any{"path": "pipe"}) }()

	select {
	case result := <-done:
		if !strings.Contains(result, "not a regular file") {
			test.Errorf("pipe: %q", result)
		}

	case <-time.After(5 * time.Second):
		test.Fatal("reading a named pipe blocks")
	}

	if result := callTool(test, directory, "focus__read", map[string]any{"path": "huge.log"}); !strings.Contains(result, "too large to read whole") {
		test.Errorf("huge file: %q", result)
	}

	// Editing or writing a pipe would block the same way.
	for toolName, arguments := range map[string]map[string]any{
		"focus__edit":  {"path": "pipe", "old_string": "a", "new_string": "b"},
		"focus__write": {"path": "pipe", "content": "b"},
	} {
		go func() { done <- callTool(test, directory, toolName, arguments) }()

		select {
		case result := <-done:
			if !strings.Contains(result, "not a regular file") {
				test.Errorf("%s on a pipe: %q", toolName, result)
			}

		case <-time.After(5 * time.Second):
			test.Fatalf("%s on a named pipe blocks", toolName)
		}
	}
}
