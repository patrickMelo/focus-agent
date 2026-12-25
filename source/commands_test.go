package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tools "github.com/patrickMelo/focus-tools/package"
)

// TestCommands tries every built-in command the way small models call
// them. It really runs them, in a folder of its own.
func TestCommands(test *testing.T) {
	searchPage, err := os.ReadFile("testdata/duckduckgo.html")

	if err != nil {
		test.Fatal(err)
	}

	// The web commands reach a server of the test's own.
	webServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/html/" {
			response.Write(searchPage)
			return
		}

		response.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(response, "A page of the test.")
	}))

	test.Cleanup(webServer.Close)
	useLocalWebClient(test)

	savedSearchAddress := searchAddress
	searchAddress = webServer.URL + "/html/"
	test.Cleanup(func() { searchAddress = savedSearchAddress })

	directory := test.TempDir()
	writeTestFile(test, directory, "notes.md", "one\n")
	writeTestFile(test, directory, "to_move.txt", "moved\n")
	writeTestFile(test, directory, "to_delete.txt", "old\n")
	writeTestFile(test, directory, "to_edit.txt", "before\n")

	if err := os.Mkdir(filepath.Join(directory, "docs"), 0o755); err != nil {
		test.Fatal(err)
	}

	test.Chdir(directory)

	skillStore = NewSkillStore(directory, SkillsConfig{})
	test.Cleanup(func() { skillStore = nil })
	writeSkillFile(test, directory, "notes", "---\nname: notes\ndescription: Writes notes.\n---\n\nStep one.\n")

	tools.Check(test, builtinRunner,
		tools.Sample{Command: "list", Arguments: `{"path":"."}`},
		tools.Sample{Command: "search", Arguments: `{"pattern":"one"}`},
		tools.Sample{Command: "read", Arguments: `{"path":"notes.md"}`},
		tools.Sample{Command: "skill", Arguments: `{"name":"notes"}`},
		tools.Sample{Command: "move", Arguments: `{"from":"to_move.txt","to":"docs/moved.txt"}`},
		tools.Sample{Command: "delete", Arguments: `{"path":"to_delete.txt"}`},
		tools.Sample{Command: "write", Arguments: `{"path":"written.txt","content":"new\n"}`},
		// An edit changes only a file the model has read.
		tools.Sample{Command: "edit", Arguments: `{"path":"to_edit.txt","old_string":"before","new_string":"after"}`, After: []tools.Sample{{Command: "read", Arguments: `{"path":"to_edit.txt"}`}}},
		tools.Sample{Command: "shell", Arguments: `{"command":"echo hello"}`},
		tools.Sample{Command: "web_search", Arguments: `{"query":"golang html parser"}`},
		// A second fetch is from the cache, and says how old the copy is.
		tools.Sample{Command: "fetch", Arguments: fmt.Sprintf(`{"url":%q}`, webServer.URL+"/page"), Varies: true},
	)
}

func TestCommandSchemaNamesTheTool(test *testing.T) {
	schema := string(commandSchema(listCommand))

	if !strings.HasPrefix(schema, `{"type":"function","function":{"name":"focus__list",`) || !strings.Contains(schema, `"depth"`) {
		test.Errorf("schema: %s", schema)
	}
}

// TestListThroughAgent runs focus__list as a turn does: its arguments are
// repaired before it runs, and its record keeps what the page shows.
func TestListThroughAgent(test *testing.T) {
	agent, directory := newCheckedAgent(test)
	writeTestFile(test, directory, "notes.md", "one\n")

	var displays []*tools.Display

	results := runCalls(test, agent, ToolCall{ID: "c1", Name: "focus__list", Arguments: `{"depth":"9"}`})

	for _, record := range agent.records {
		if record.Role == "tool" {
			displays = append(displays, record.Display)
		}
	}

	if len(results) != 1 || !strings.Contains(results[0], "notes.md") || !strings.Contains(results[0], "[note:") {
		test.Fatalf("result: %q", results)
	}

	if len(displays) != 1 || displays[0] == nil || displays[0].Outcome != tools.Succeeded {
		test.Fatalf("display: %+v", displays)
	}
}

// TestListRefusals: a mistake is answered in Focus's names for the tools,
// and a file to list is pointed to focus__read.
func TestListRefusals(test *testing.T) {
	agent, directory := newCheckedAgent(test)
	writeTestFile(test, directory, "notes.md", "one\n")

	results := runCalls(test, agent,
		ToolCall{ID: "c1", Name: "focus__list", Arguments: `{"path":"notes.md"}`},
		ToolCall{ID: "c2", Name: "focus__list", Arguments: `{"path":"missing"}`},
		ToolCall{ID: "c3", Name: "focus__list", Arguments: `{"colour":"red"}`},
	)

	if len(results) != 3 {
		test.Fatalf("results: %q", results)
	}

	if !strings.HasPrefix(results[0], "Error: ") || !strings.Contains(results[0], "focus__read") {
		test.Errorf("a file: %q", results[0])
	}

	if !strings.HasPrefix(results[1], "Error: missing does not exist") || strings.Contains(results[1], "Try other arguments") {
		test.Errorf("a missing path: %q", results[1])
	}

	if !strings.HasPrefix(results[2], "Error: ") {
		test.Errorf("an unknown argument: %q", results[2])
	}
}

// TestLongListInPages: a list longer than the output limit comes a page at
// a time, and the model is told how to read on.
func TestLongListInPages(test *testing.T) {
	limits := defaultLimits()
	limits.OutputKB = 2
	setLimits(limits)
	test.Cleanup(func() { setLimits(defaultLimits()) })

	directory := test.TempDir()

	for number := range 300 {
		writeTestFile(test, directory, fmt.Sprintf("file_%03d.txt", number), "x")
	}

	first := callTool(test, directory, "focus__list", map[string]any{})

	if len(first) > 2048 || !strings.Contains(first, "file_000.txt") || !strings.Contains(first, "offset") {
		test.Fatalf("first page (%d bytes):\n%s", len(first), first)
	}

	last := callTool(test, directory, "focus__list", map[string]any{"find": "file_299"})

	if !strings.Contains(last, "file_299.txt") {
		test.Errorf("found:\n%s", last)
	}
}

// TestLibraryRefusesRepeatsUntilChanged: the library refuses a list made
// again and again, and lists anew once a tool outside it changed something.
func TestLibraryRefusesRepeatsUntilChanged(test *testing.T) {
	agent, directory := newCheckedAgent(test)
	writeTestFile(test, directory, "notes.md", "one\n")

	list := ToolCall{Name: "focus__list", Arguments: `{}`}
	shell := ToolCall{Name: "focus__shell", Arguments: `{"command":"touch new.md"}`}
	results := runCalls(test, agent, list, list, list, shell, list)

	if len(results) != 5 {
		test.Fatalf("results: %q", results)
	}

	if strings.HasPrefix(results[1], "Error:") || !strings.HasPrefix(results[2], "Error:") {
		test.Errorf("the third list should be refused:\n%q", results[:3])
	}

	if !strings.Contains(results[4], "new.md") {
		test.Errorf("after the shell changed the folder:\n%s", results[4])
	}
}

// TestSavedDisplayIsCut: a record keeps at most maxDisplayBytes of what
// the page shows, and says that it is not all.
func TestSavedDisplayIsCut(test *testing.T) {
	agent, _ := newCheckedAgent(test)
	long := strings.Repeat("a line of text\n", maxDisplayBytes/10)
	output := tools.Output{Text: "shown", Outcome: tools.Succeeded, Result: tools.Result{Blocks: []tools.Block{{Kind: tools.TextBlock, Text: long}}}}

	agent.addOutput(ToolCall{ID: "c1", Name: "focus__list"}, output, "")

	display := agent.records[len(agent.records)-1].Display

	if display == nil || !display.IsCut {
		test.Fatalf("display: %+v", display)
	}

	if encoded, _ := json.Marshal(display); len(encoded) > maxDisplayBytes {
		test.Errorf("the saved display has %d bytes", len(encoded))
	}
}

// TestCommandApprovals: what a built-in command needs before it runs comes
// from the library's call, with its arguments repaired as they will run.
func TestCommandApprovals(test *testing.T) {
	directory := test.TempDir()
	call := func(name, arguments string) ToolCall { return ToolCall{Name: name, Arguments: arguments} }

	for _, testCase := range []struct {
		call       ToolCall
		needsAsk   bool
		isRefused  bool
		trustedRef bool
	}{
		{call("focus__read", `{"path":"notes.md"}`), false, false, false},
		{call("focus__list", `{}`), false, false, false},
		{call("focus__search", `{"pattern":"x","path":"/etc"}`), true, true, false},
		{call("focus__read", `{"path":".focus/config.json"}`), false, true, true},
		{call("focus__skill", `{"name":"notes"}`), false, false, false},
		{call("focus__read_rest", `{"id":"r1"}`), false, false, false},
		{call("focus__web_search", `{"query":"go"}`), true, false, false},
		{call("focus__fetch", `{"url":"https://go.dev"}`), true, false, false},
	} {
		if got := needsApproval(directory, testCase.call); got != testCase.needsAsk {
			test.Errorf("%s %s: asks %v", testCase.call.Name, testCase.call.Arguments, got)
		}

		if refusal := pathRefusal(directory, false, testCase.call); (refusal != "") != testCase.isRefused {
			test.Errorf("%s %s untrusted: refusal %q", testCase.call.Name, testCase.call.Arguments, refusal)
		}

		if refusal := pathRefusal(directory, true, testCase.call); (refusal != "") != testCase.trustedRef {
			test.Errorf("%s %s trusted: refusal %q", testCase.call.Name, testCase.call.Arguments, refusal)
		}
	}
}

// TestCommandAllowRules: a rule matches the subjects the library names,
// paths made absolute, so that a path the model quoted with spaces or
// wrote another way is still the same path.
func TestCommandAllowRules(test *testing.T) {
	directory := test.TempDir()
	rules := []string{"focus__read docs/*", "focus__fetch https://go.dev/*"}

	for arguments, want := range map[string]bool{
		`{"path":"docs/a.md"}`:       true,
		`{"path":" docs/a.md "}`:     true,
		`{"path":"./docs/a.md"}`:     true,
		`{"path":"docs/../a.md"}`:    false,
		`{"path":"notes/docs.md"}`:   false,
		`{"path":"/elsewhere/a.md"}`: false,
	} {
		if got := isAllowedByRules(rules, directory, ToolCall{Name: "focus__read", Arguments: arguments}); got != want {
			test.Errorf("read %s: allowed %v", arguments, got)
		}
	}

	if !isAllowedByRules(rules, directory, ToolCall{Name: "focus__fetch", Arguments: `{"url":"https://go.dev/doc"}`}) {
		test.Error("a fetch the rule covers asked")
	}

	if rule := suggestedRule(directory, ToolCall{Name: "focus__fetch", Arguments: `{"url":"https://go.dev/doc"}`}); rule != "focus__fetch https://go.dev/doc" {
		test.Errorf("suggested rule %q", rule)
	}

	// web_search names nothing a rule could match, so a rule for it names
	// the whole tool.
	if _, err := parseApprovalRule("focus__web_search golang*"); err == nil {
		test.Error("a rule naming a search was taken")
	}

	if _, err := parseApprovalRule("focus__list docs/*"); err != nil {
		test.Errorf("a rule naming a folder to list: %v", err)
	}
}

// A saved session shows its calls as they were shown: a built-in command
// is described again from its arguments, and its result keeps its display.
// Any other tool is left to the page to describe.
func TestReplayKeepsCallViewAndDisplay(test *testing.T) {
	edit := ToolCall{ID: "1", Name: "focus__edit", Arguments: `{"path":"main.go","old_string":"a","new_string":"b\nc"}`}
	other := ToolCall{ID: "2", Name: "demo__echo", Arguments: `{"text":"hi"}`}
	display := &tools.Display{Outcome: tools.Succeeded, Measure: "3 lines"}

	records := []Record{
		{Message: Message{Role: "assistant", ToolCalls: []ToolCall{edit, other}}},
		{Message: Message{Role: "tool", ToolCallID: "1", Content: "Edited main.go."}, Display: display},
		{Message: Message{Role: "tool", ToolCallID: "2", Content: "hi"}},
	}

	calls := map[string]Event{}
	results := map[string]Event{}

	for _, event := range eventsFromRecords(records) {
		switch event.Type {
		case "tool_call":
			calls[event.ID] = event
		case "tool_result":
			results[event.ID] = event
		}
	}

	view := calls["1"].Call

	if view == nil || view.Summary != "main.go" || view.Measure != "+2 −1" || len(view.Preview) != 1 || view.Preview[0].Kind != tools.DiffBlock {
		test.Errorf("the edit's view: %+v", view)
	}

	if results["1"].Display != display {
		test.Errorf("the edit's display was not replayed: %+v", results["1"].Display)
	}

	if calls["2"].Call != nil || results["2"].Display != nil {
		test.Errorf("an MCP tool got a view or display: %+v, %+v", calls["2"].Call, results["2"].Display)
	}
}

// A read the model gets only part of says which lines, and the page's
// display keeps it, cut for the record as it is, so that the card can dim
// the rest.
func TestPartReadKeepsShownLines(test *testing.T) {
	directory := test.TempDir()
	writeTestFile(test, directory, "long.txt", strings.Repeat("a line of text that takes some room\n", 2000))

	prepared, err := builtinRunner.Prepare("read", json.RawMessage(`{"path":"long.txt","offset":50}`))

	if err != nil {
		test.Fatal(err)
	}

	output := runBuiltinCommand(test.Context(), directory, prepared, commandCaller(func(string) bool { return true }))
	display := output.Display().Cut(maxDisplayBytes)

	if len(display.Shown) == 0 || display.Shown[0].First != 50 || display.Shown[0].Last >= 2000 {
		test.Fatalf("shown %+v, measure %q", display.Shown, display.Measure)
	}

	data, _ := json.Marshal(display)

	if !strings.Contains(string(data), `"shown":[{"block":0,"first":50,`) {
		test.Errorf("the page gets %.300s", data)
	}
}
