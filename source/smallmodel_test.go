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

// A reply that only looks like an answer gets one more round, with a note
// that says what went wrong; each kind of slip once. The requests leave the
// temperature to the server, cap the reply and ask for parallel calls.
func TestSlipsGetAnotherRound(test *testing.T) {
	var lastMessages []string
	var requests []map[string]any

	replies := []string{
		`{"content":"<tool_call>{\"name\": \"focus__list\"}</tool_call>"}`,
		`{"content":"Now I will list the files:"}`,
		`{"content":"Now I will read one:"}`,
	}

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if serveTestSideCalls(response, request) {
			return
		}

		var body map[string]any
		json.NewDecoder(request.Body).Decode(&body)
		requests = append(requests, body)

		messages := body["messages"].([]any)
		lastMessages = append(lastMessages, messages[len(messages)-1].(map[string]any)["content"].(string))

		fmt.Fprintf(response, "data: {\"choices\":[{\"delta\":%s}]}\n\ndata: [DONE]\n\n", replies[len(requests)-1])
	}))
	defer server.Close()

	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	test.Cleanup(session.Close)

	agent := NewAgent(&Client{BaseURL: server.URL}, directory, "prompt", session, nil, func(Event) {})
	agent.contextSize = 100_000

	if err := agent.Send(test.Context(), "look around", nil, Toggles{}); err != nil {
		test.Fatal(err)
	}

	if len(lastMessages) != 3 || lastMessages[1] != slipNotes[slipCallAsText] || lastMessages[2] != slipNotes[slipAnnouncedOnly] {
		test.Fatalf("last messages %q", lastMessages)
	}

	for _, message := range agent.history {
		if strings.HasPrefix(message.Content, "Note from Focus") {
			test.Error("a note was kept in the history")
		}
	}

	if _, hasTemperature := requests[0]["temperature"]; hasTemperature || requests[0]["max_tokens"] != float64(32768) || requests[0]["parallel_tool_calls"] != true {
		test.Errorf("request fields %v %v %v", requests[0]["temperature"], requests[0]["max_tokens"], requests[0]["parallel_tool_calls"])
	}
}

func TestReplySlip(test *testing.T) {
	for _, testCase := range []struct {
		content, finishReason, slip string
	}{
		{"Done: the tests pass.", "stop", ""},
		{"Here is the plan.", "", ""},
		{"", "", slipEmpty},
		{"  \n", "", slipEmpty},
		{"Half an answ", "length", slipCutOff},
		{`<function=focus__read><parameter=path>a.go</parameter></function>`, "", slipCallAsText},
		{`{"name": "focus__read", "arguments": {"path": "a.go"}}`, "", slipCallAsText},
		{"Let me look at the tests:", "", slipAnnouncedOnly},
	} {
		if slip := replySlip(Message{Content: testCase.content}, testCase.finishReason); slip != testCase.slip {
			test.Errorf("%q: slip %q, want %q", testCase.content, slip, testCase.slip)
		}
	}
}

// Reasoning goes back to the model only after the last user message: the
// turn going on, not the ones before it.
func TestReasoningSentWithinTurn(test *testing.T) {
	messages := []Message{
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: "old", Thinking: "old plan"},
		{Role: "user", Content: "second"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "focus__list", Arguments: "{}"}}, Thinking: "new plan"},
		{Role: "tool", ToolCallID: "c1", Content: "a.go"},
	}

	data, _ := json.Marshal(wireMessages(messages, nil))
	text := string(data)

	if strings.Contains(text, "old plan") || !strings.Contains(text, `"reasoning_content":"new plan"`) || !strings.Contains(text, `"tool_calls"`) {
		test.Errorf("wired %s", text)
	}

	if promptBytes("", messages, nil) != promptBytes("", messages[:3], nil)+len("new plan")+len("focus__list{}")+len("a.go") {
		test.Error("the reasoning sent is not counted in the prompt's size")
	}
}

func TestPlaceholderLines(test *testing.T) {
	for line, isPlaceholder := range map[string]bool{
		"// ... existing code ...":               true,
		"    # rest of the file unchanged":       true,
		"/* other methods unchanged */":          true,
		"<!-- ... -->":                           false,
		"...":                                    false,
		"// Rest of the line is the value.":      false,
		"x = other(...)":                         false,
		"// previous code remains the same":      true,
		"return nil":                             false,
		"// ... more code here":                  true,
		"# Existing users keep their setting.":   false,
		"existing.push(...newItems);":            false,
		"others = [...others, item]":             false,
		"previous = {...previous, done: true}":   false,
		"remaining = ...":                        false,
		"// ... (existing code) ...":             true,
		"// rest of the code (unchanged)":        true,
		"// ... existing code (unchanged) ...":   true,
		"// Otherwise the value stays the same.": false,
		"# Moreover, the order is unchanged.":    false,
		"call(...args)":                          false,
		"{...state}":                             false,
	} {
		if tools.IsStandIn(line) != isPlaceholder {
			test.Errorf("%q: placeholder %v", line, !isPlaceholder)
		}
	}
}

// A write or edit that would put a placeholder in place of code is refused,
// with an error that says why; a line the file already has is its own. A write
// says how long the file was.
func TestPlaceholderWriteRefused(test *testing.T) {
	agent, directory := newCheckedAgent(test)
	writeTestFile(test, directory, "main.go", "package main\n\n// ... existing code ...\nfunc main() {}\n")

	read := ToolCall{Name: "focus__read", Arguments: `{"path":"main.go"}`}
	placeholderWrite := ToolCall{Name: "focus__write", Arguments: `{"path":"main.go","content":"package main\n// ... rest of the file unchanged\n"}`}
	placeholderEdit := ToolCall{Name: "focus__edit", Arguments: `{"path":"main.go","old_string":"func main() {}","new_string":"func main() {\n\t// other code unchanged\n}"}`}
	ownLine := ToolCall{Name: "focus__write", Arguments: `{"path":"main.go","content":"package main\n// ... existing code ...\n"}`}
	results := runCalls(test, agent, read, placeholderWrite, placeholderEdit, ownLine)

	if !strings.Contains(results[1], "stands for code it leaves out") || !strings.Contains(results[2], "focus__edit puts new_string in") {
		test.Errorf("placeholders: %q", results[1:3])
	}

	if results[3] != "Replaced all of main.go: it had 4 lines, now 2 lines." {
		test.Errorf("a line the file had: %q", results[3])
	}
}

// A path that does not exist names the files of the same name.
func TestMissingPathSuggestions(test *testing.T) {
	directory := test.TempDir()

	if err := os.MkdirAll(filepath.Join(directory, "source"), 0o755); err != nil {
		test.Fatal(err)
	}

	writeTestFile(test, directory, "source/main.go", "package main\n")

	if result := callTool(test, directory, "focus__read", map[string]any{"path": "src/main.go"}); !strings.Contains(result, "Did you mean source/main.go?") {
		test.Errorf("read: %q", result)
	}

	if result := callTool(test, directory, "focus__delete", map[string]any{"path": "nothing.go"}); strings.Contains(result, "Did you mean") || !strings.Contains(result, "does not exist") {
		test.Errorf("no such name: %q", result)
	}
}

// Arguments that are not JSON get an error that says where, and the
// history keeps {} in their place.
func TestMalformedArguments(test *testing.T) {
	_, err := checkArguments(findTool("focus__read"), `{"path": "a.go`)

	if err == nil || !strings.Contains(err.Error(), "not valid JSON") || !strings.Contains(err.Error(), "at byte") {
		test.Errorf("error %v", err)
	}

	reply := Message{Role: "assistant", ToolCalls: []ToolCall{{Name: "focus__read", Arguments: `{"path": "a.go`}, {Name: "focus__list", Arguments: `{"path":"source"}`}}}
	kept := withValidArguments(reply)

	if kept.ToolCalls[0].Arguments != "{}" || kept.ToolCalls[1].Arguments != `{"path":"source"}` || reply.ToolCalls[0].Arguments != `{"path": "a.go` {
		test.Errorf("kept %+v, reply %+v", kept.ToolCalls, reply.ToolCalls)
	}
}
