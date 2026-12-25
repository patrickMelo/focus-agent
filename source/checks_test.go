package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// runCalls runs calls in the main conversation and returns their results.
func runCalls(test *testing.T, agent *Agent, calls ...ToolCall) []string {
	test.Helper()

	var results []string

	agent.emit = func(event Event) {
		if event.Type == "tool_result" {
			results = append(results, event.Text)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	agent.runTools(ctx, calls, "")

	return results
}

// newCheckedAgent makes a trusted agent with every built-in tool offered,
// and edit, write and shell allowed, in a new project folder.
func newCheckedAgent(test *testing.T) (*Agent, string) {
	test.Helper()

	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	test.Cleanup(func() { session.Close() })

	agent := NewAgent(nil, directory, "base prompt", session, nil, func(Event) {})
	agent.isTrusted = true
	agent.tools = agent.availableTools()
	agent.SetAllowRules([]string{"focus__edit", "focus__write", "focus__shell"})

	return agent, directory
}

func TestGuessToolName(test *testing.T) {
	offered := []string{"focus__read", "focus__shell", "github__create_issue"}

	for name, want := range map[string]string{
		"read_file": "focus__read", "bash": "focus__shell", "read": "focus__read", "functions.focus__read": "focus__read",
		"github_create_issue": "github__create_issue", "github.create_issue": "github__create_issue", "focus_read": "focus__read",
		"write_file": "", "nonsense": "",
	} {
		if got := guessToolName(name, offered); got != want {
			test.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestCheckArguments(test *testing.T) {
	// focus__read as it was before the library, as checkArguments still
	// checks the tools outside it.
	read := &Tool{Name: "focus__read", Schema: json.RawMessage(`{"type":"function","function":{"name":"focus__read","parameters":{"type":"object","properties":{
		"path":{"type":"string"},"offset":{"type":"integer"},"limit":{"type":"integer"}},"required":["path"]}}}`)}

	if _, err := checkArguments(read, `{"file_path":"a.go"}`); err == nil || !strings.Contains(err.Error(), "no argument file_path; focus__read takes limit, offset, path") {
		test.Errorf("an unknown argument: %v", err)
	}

	if _, err := checkArguments(read, `{"offset":2}`); err == nil || !strings.Contains(err.Error(), "needs path") {
		test.Errorf("a missing argument: %v", err)
	}

	if arguments, err := checkArguments(read, `{"path":"a.go","offset":"10","limit":20.0}`); err != nil || !strings.Contains(arguments, `"offset":10`) || !strings.Contains(arguments, `"limit":20`) {
		test.Errorf("numbers as text: %s, %v", arguments, err)
	}

	if _, err := checkArguments(read, `{"path":"a.go","offset":"ten"}`); err == nil {
		test.Error("offset ten was taken")
	}

	if arguments, err := checkArguments(read, `{"path":"a.go"}`); err != nil || arguments != `{"path":"a.go"}` {
		test.Errorf("a correct call was changed: %s, %v", arguments, err)
	}

	// null is how a small model leaves an argument to its default.
	if arguments, err := checkArguments(read, `{"path":"a.go","offset":null,"limit":null}`); err != nil || strings.Contains(arguments, "null") {
		test.Errorf("null numbers: %s, %v", arguments, err)
	}

	if _, err := checkArguments(read, `{"offset":null}`); err == nil || !strings.Contains(err.Error(), "needs path") {
		test.Errorf("a missing path among nulls: %v", err)
	}

	if _, err := checkArguments(read, `["a.go"]`); err == nil {
		test.Error("an array was taken as arguments")
	}
}

// A file is edited only as the model last saw it.
func TestEditNeedsRead(test *testing.T) {
	agent, directory := newCheckedAgent(test)
	writeTestFile(test, directory, "notes.md", "one\n")

	edit := ToolCall{ID: "edit", Name: "focus__edit", Arguments: `{"path":"notes.md","old_string":"one","new_string":"two"}`}
	results := runCalls(test, agent, edit)

	if !strings.Contains(results[0], "notes.md was not read") {
		test.Errorf("an unread file was edited: %q", results[0])
	}

	results = runCalls(test, agent, ToolCall{ID: "read", Name: "focus__read", Arguments: `{"path":"notes.md"}`}, edit)

	if !strings.Contains(results[1], "Edited notes.md") {
		test.Errorf("a read file was not edited: %q", results[1])
	}

	// Its own edit leaves the file known: a second edit needs no reading.
	results = runCalls(test, agent, ToolCall{ID: "edit2", Name: "focus__edit", Arguments: `{"path":"notes.md","old_string":"two","new_string":"three"}`})

	if !strings.Contains(results[0], "Edited notes.md") {
		test.Errorf("an edit after an edit: %q", results[0])
	}

	// Someone else changed it; the size alone tells, whatever the clock.
	writeTestFile(test, directory, "notes.md", "changed by the user\n")
	results = runCalls(test, agent, ToolCall{ID: "edit3", Name: "focus__edit", Arguments: `{"path":"notes.md","old_string":"user","new_string":"model"}`})

	if !strings.Contains(results[0], "changed since you read it") {
		test.Errorf("a file changed outside was edited: %q", results[0])
	}

	// A file only listed is not read. The refusal comes before the user
	// would be asked.
	writeTestFile(test, directory, "old.md", "old\n")
	results = runCalls(test, agent, ToolCall{ID: "list", Name: "focus__list", Arguments: `{}`}, ToolCall{ID: "write-old", Name: "focus__write", Arguments: `{"path":"old.md","content":"new"}`})

	if !strings.Contains(results[1], "old.md was not read") || readTestFile(test, directory, "old.md") != "old\n" {
		test.Errorf("an unread file was replaced: %q", results[1])
	}

	if _, _, refusal := agent.checkCall(ToolCall{Name: "focus__write", Arguments: `{"path":"old.md","content":"new"}`}, ""); !strings.Contains(refusal, "To read it, call focus__read with path") {
		test.Errorf("checkCall lets an unread file be replaced: %q", refusal)
	}

	// A new file needs no reading.
	results = runCalls(test, agent, ToolCall{ID: "write", Name: "focus__write", Arguments: `{"path":"new.md","content":"x"}`})

	if !strings.Contains(results[0], "Created new.md") {
		test.Errorf("a new file: %q", results[0])
	}
}

// The same call a third time in a row, or after failing twice, is refused
// without running: by the library for its commands, and by Focus's call log
// for the tools outside it.
func TestRepeatedCalls(test *testing.T) {
	agent, directory := newCheckedAgent(test)
	writeTestFile(test, directory, "notes.md", "one\n")

	read := ToolCall{Name: "focus__read", Arguments: `{"path":"notes.md"}`}
	results := runCalls(test, agent, read, read, read)

	if strings.HasPrefix(results[1], "Error") || !strings.Contains(results[2], "already answered 2 times") {
		test.Errorf("results %q", results)
	}

	// Another look in between does not make it fine: nothing changed.
	results = runCalls(test, agent, ToolCall{Name: "focus__list", Arguments: `{}`}, read)

	if !strings.Contains(results[1], "already answered 2 times") {
		test.Errorf("a read after a list: %q", results[1])
	}

	// A call that may change files does.
	results = runCalls(test, agent, ToolCall{Name: "focus__write", Arguments: `{"path":"other.md","content":"x"}`}, read)

	if strings.HasPrefix(results[1], "Error") {
		test.Errorf("a read after a write: %q", results[1])
	}

	missing := ToolCall{Name: "focus__read", Arguments: `{"path":"missing.md"}`}
	results = runCalls(test, agent, missing, ToolCall{Name: "focus__list", Arguments: `{}`}, missing, ToolCall{Name: "focus__list", Arguments: `{"depth":2}`}, missing)

	if !strings.Contains(results[4], "already failed 2 times") {
		test.Errorf("a call that keeps failing: %q", results[4])
	}

	// A new turn starts over.
	agent.callLogs = nil
	agent.startConversations()

	if results = runCalls(test, agent, missing); strings.Contains(results[0], "already failed") {
		test.Errorf("a new turn: %q", results[0])
	}

	// Focus's own log refuses the same shell command a third time in a row.
	shell := ToolCall{Name: "focus__shell", Arguments: `{"command":"echo same"}`}

	if results = runCalls(test, agent, shell, shell, shell); !strings.Contains(results[2], "times in a row") {
		test.Errorf("a shell command again and again: %q", results)
	}
}

// A subagent is not offered focus__subagent, so a guess must not name it.
func TestUnknownToolForSubagent(test *testing.T) {
	agent, _ := newCheckedAgent(test)

	if result := agent.unknownToolResult("agent", ""); !strings.Contains(result, subagentToolName) {
		test.Fatalf("the main turn should be pointed to %s, got %q", subagentToolName, result)
	}

	if result := agent.unknownToolResult("agent", "call-1"); strings.Contains(result, subagentToolName) {
		test.Fatalf("a subagent was pointed to %s, which it is not offered: %q", subagentToolName, result)
	}
}
