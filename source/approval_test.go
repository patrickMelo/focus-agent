package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func shellCall(command string) ToolCall {
	arguments, _ := json.Marshal(map[string]string{"command": command})

	return ToolCall{Name: "focus__shell", Arguments: string(arguments)}
}

func pathCall(toolName, path string) ToolCall {
	fields := map[string]string{"path": path}

	// The library checks the arguments before it names the subjects, so a
	// call has all a real one has.
	switch toolName {
	case "focus__edit":
		fields["old_string"], fields["new_string"] = "old", "new"
	case "focus__write":
		fields["content"] = "new"
	}

	arguments, _ := json.Marshal(fields)

	return ToolCall{Name: toolName, Arguments: string(arguments)}
}

func TestShellRules(test *testing.T) {
	rules := []string{"focus__shell go test *", "focus__shell git status"}

	cases := []struct {
		command   string
		isAllowed bool
	}{
		{"go test ./source", true},
		{"git status", true},
		{"git status --short", false},
		{"go build .", false},
	}

	// A command that carries another along is FuzzShellRule's: its seeds
	// run with the tests.
	directory := test.TempDir()

	for _, testCase := range cases {
		if got := isAllowedByRules(rules, directory, shellCall(testCase.command)); got != testCase.isAllowed {
			test.Errorf("%q: allowed %v, want %v", testCase.command, got, testCase.isAllowed)
		}
	}
}

func TestPathRules(test *testing.T) {
	directory := test.TempDir()
	home, _ := os.UserHomeDir()

	os.MkdirAll(filepath.Join(directory, "source"), 0o755)
	os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(directory, "source", "keys"))

	rules := []string{"focus__edit source/*", "focus__read ~/go/pkg/*", "focus__write"}

	cases := []struct {
		call      ToolCall
		isAllowed bool
	}{
		{pathCall("focus__edit", "source/main.go"), true},
		{pathCall("focus__edit", "README.md"), false},
		{pathCall("focus__read", filepath.Join(home, "go/pkg/mod/x.go")), true},
		{pathCall("focus__read", filepath.Join(home, ".ssh/id_ed25519")), false},
		{pathCall("focus__write", "anything.txt"), true},
	}

	for _, testCase := range cases {
		if got := isAllowedByRules(rules, directory, testCase.call); got != testCase.isAllowed {
			test.Errorf("%s %s: allowed %v, want %v", testCase.call.Name, testCase.call.Arguments, got, testCase.isAllowed)
		}
	}

	// A link inside the allowed folder leads out of it: refused before any
	// rule is looked at.
	if refusal := pathRefusal(directory, true, pathCall("focus__edit", "source/keys/id_ed25519")); !strings.Contains(refusal, "symbolic link") {
		test.Errorf("edit through a link: %q", refusal)
	}
}

func TestOtherRules(test *testing.T) {
	fetchArguments, _ := json.Marshal(map[string]string{"url": "https://go.dev/doc/effective_go"})
	rules := []string{"focus__fetch https://go.dev/*", "demo__*"}
	directory := test.TempDir()

	if !isAllowedByRules(rules, directory, ToolCall{Name: "focus__fetch", Arguments: string(fetchArguments)}) {
		test.Error("a fetch from go.dev asks")
	}

	if !isAllowedByRules(rules, directory, ToolCall{Name: "demo__echo", Arguments: "{}"}) {
		test.Error("an MCP tool named by a pattern asks")
	}

	if isAllowedByRules(rules, directory, ToolCall{Name: "docs__search", Arguments: "{}"}) {
		test.Error("an MCP tool no rule names runs")
	}
}

func TestCheckApprovalRules(test *testing.T) {
	rules, err := checkApprovalRules([]string{" focus__shell go test * ", "", "focus__edit"})

	if err != nil || len(rules) != 2 || rules[0] != "focus__shell go test *" {
		test.Errorf("kept rules %q, error %v", rules, err)
	}

	if _, err := checkApprovalRules([]string{"$(rm) x"}); err == nil {
		test.Error("a rule without a tool's name is kept")
	}

	// These tools give no subject, so such a rule could never match.
	for _, rule := range []string{"focus__web_search golang*", "demo__echo hi"} {
		if _, err := checkApprovalRules([]string{rule}); err == nil {
			test.Errorf("%q is kept", rule)
		}
	}

	if _, err := checkApprovalRules([]string{"demo__* x", "focus__fetch https://go.dev/*"}); err != nil {
		test.Errorf("a subject on a pattern or a tool that has one is refused: %v", err)
	}
}

func TestSuggestedRule(test *testing.T) {
	directory := test.TempDir()

	cases := []struct {
		call ToolCall
		rule string
	}{
		{shellCall("go test ./source"), "focus__shell go test ./source"},
		{shellCall("go test ./... 2>&1 | tail"), ""},
		{pathCall("focus__edit", "source/main.go"), "focus__edit source/main.go"},
		{ToolCall{Name: "demo__echo", Arguments: "{}"}, "demo__echo"},
	}

	for _, testCase := range cases {
		if got := suggestedRule(directory, testCase.call); got != testCase.rule {
			test.Errorf("%s %s: rule %q, want %q", testCase.call.Name, testCase.call.Arguments, got, testCase.rule)
		}
	}
}

// The model may change AGENTS.md, its own instructions, but always asks:
// no rule covers it, and Always Allow offers none.
func TestInstructionsAlwaysAsk(test *testing.T) {
	directory := test.TempDir()
	os.WriteFile(filepath.Join(directory, instructionsFileName), []byte("Be brief."), 0o644)
	os.Symlink(instructionsFileName, filepath.Join(directory, "rules.md"))

	rules := []string{"focus__edit *", "focus__write", "focus__*", "focus__shell sed *", "fs__*", "focus___*"}

	for _, call := range []ToolCall{
		{Name: "focus__edit", Arguments: `{"path":"AGENTS.md","old_string":"brief","new_string":"short"}`},
		{Name: "focus__write", Arguments: `{"path":"./AGENTS.md","content":"x"}`},
		{Name: "focus__move", Arguments: `{"from":"AGENTS.md","to":"old.md"}`},
		{Name: "focus__delete", Arguments: `{"path":"AGENTS.md"}`},
		{Name: "focus__shell", Arguments: `{"command":"sed -i s/brief/short/ AGENTS.md"}`},
		{Name: "focus__shell", Arguments: `{"command":"sed -i s/brief/short/ AGENTS\u002emd"}`},
		{Name: "fs__write_file", Arguments: `{"path":"AGENTS.md","content":"x"}`},
		{Name: "fs__edit_file", Arguments: `{"edits":[{"path":"AGENTS\u002emd"}]}`},
		// An MCP server named focus_ is not Focus.
		{Name: "focus___write", Arguments: `{"path":"AGENTS.md","content":"x"}`},
	} {
		// It asks even when the tool itself would not, as an MCP server's
		// set not to ask.
		if !changesInstructions(directory, call) {
			test.Errorf("%s %s is not taken for a change to AGENTS.md", call.Name, call.Arguments)
		}

		if isAllowedByRules(rules, directory, call) {
			test.Errorf("%s %s ran without asking", call.Name, call.Arguments)
		}

		if rule := suggestedRule(directory, call); rule != "" {
			test.Errorf("%s %s offered the rule %q", call.Name, call.Arguments, rule)
		}
	}

	// Through a link it is refused before any rule is looked at.
	if refusal := pathRefusal(directory, true, ToolCall{Name: "focus__write", Arguments: `{"path":"rules.md","content":"x"}`}); !strings.Contains(refusal, "symbolic link") {
		test.Errorf("write through a link to AGENTS.md: %q", refusal)
	}

	if !isAllowedByRules(rules, directory, ToolCall{Name: "focus__edit", Arguments: `{"path":"README.md","old_string":"a","new_string":"b"}`}) {
		test.Error("a rule no longer covers other files")
	}

	if !isAllowedByRules(rules, directory, ToolCall{Name: "fs__write_file", Arguments: `{"path":"README.md","content":"x"}`}) {
		test.Error("an MCP rule no longer covers other files")
	}

	if result := callTool(test, directory, "focus__edit", map[string]any{"path": "AGENTS.md", "old_string": "brief", "new_string": "short"}); strings.HasPrefix(result, "Error:") {
		test.Errorf("the edit was refused: %s", result)
	}
}
