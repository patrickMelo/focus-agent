package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestNeedsContinuePrompt(t *testing.T) {
	cases := []struct {
		name    string
		history []Message
		want    bool
	}{
		{"empty", nil, false},
		{"cut off in an answer", []Message{{Role: "user"}, {Role: "assistant", Content: "Here is"}}, true},
		{"after a tool result", []Message{{Role: "user"}, {Role: "assistant"}, {Role: "tool"}}, false},
		{"before any reply", []Message{{Role: "user"}}, false},
	}

	for _, testCase := range cases {
		if got := needsContinuePrompt(testCase.history); got != testCase.want {
			t.Errorf("%s: got %v, want %v", testCase.name, got, testCase.want)
		}
	}
}

// A replayed session gives the page the times it needs for durations, and
// shows Focus's own continue message as a note, not as the user's.
func TestReplayedTimesAndContinue(t *testing.T) {
	records := []Record{
		{Message: Message{Role: "user", Content: "hello"}, Time: 1000},
		{Message: Message{Role: "assistant", Content: "Hi"}, Reasoning: "think", ThinkingMs: 1500, Time: 4000},
		{Message: Message{Role: "user", Content: continuePrompt}, Resumed: true, Time: 5000},
	}

	events := eventsFromRecords(records)
	var types []string

	for _, event := range events {
		types = append(types, event.Type)
	}

	if got, want := strings.Join(types, " "), "user reasoning text continue done"; got != want {
		t.Fatalf("got events %q, want %q", got, want)
	}

	if events[0].Time != 1000 || events[1].Duration != 1500 || events[2].Time != 4000 {
		t.Errorf("times not replayed: %+v", events[:3])
	}

	if events[3].Text != "" {
		t.Errorf("the continue note carries the prompt: %q", events[3].Text)
	}
}

// A replayed compaction says whether its summary left the running turn out,
// so the page can draw it before that turn.
func TestReplayedCompactionKeepsTurn(t *testing.T) {
	records := []Record{
		{Message: Message{Role: "user", Content: "first"}},
		{Message: Message{Role: "assistant", Content: "answer"}},
		{Message: Message{Role: "user", Content: "second"}},
		{Message: Message{Role: "compaction", Content: "summary"}, KeepFrom: 2},
		{Message: Message{Role: "assistant", Content: "answer"}},
		{Message: Message{Role: "user", Content: "third"}},
		{Message: Message{Role: "assistant", Content: "answer"}},
		{Message: Message{Role: "compaction", Content: "summary"}, KeepFrom: 7},
	}

	var keepsTurn []bool

	for _, event := range eventsFromRecords(records) {
		if event.Type == "compaction" {
			keepsTurn = append(keepsTurn, event.KeepsTurn)
		}
	}

	if len(keepsTurn) != 2 || !keepsTurn[0] || keepsTurn[1] {
		t.Fatalf("keeps_turn = %v, want [true false]", keepsTurn)
	}
}

// A Continue that sent the model nothing still shows on replay, stays out
// of what the model is sent, and starts a turn of its own.
func TestContinueMarkerReplayed(t *testing.T) {
	records := []Record{
		{Message: Message{Role: "user", Content: "question"}},
		{Message: Message{Role: "assistant", ToolCalls: []ToolCall{{ID: "call", Name: "focus__read"}}}},
		{Message: Message{Role: "tool", ToolCallID: "call", Content: "file"}},
		{Message: Message{Role: "continue"}},
		{Message: Message{Role: "assistant", Content: "answer"}},
	}

	continues := 0

	for _, event := range eventsFromRecords(records) {
		if event.Type == "continue" {
			continues++
		}
	}

	if continues != 1 {
		t.Errorf("continue events = %d, want 1", continues)
	}

	history, _ := buildHistory(records)

	for _, message := range history {
		if message.Role == "continue" {
			t.Fatal("the continue marker reached the model's history")
		}
	}

	if turnStart := currentTurnStart(records); turnStart != 3 {
		t.Errorf("turn start = %d, want 3, the Continue", turnStart)
	}
}

// After a reply whose write failed, Continue goes on from what the file
// holds: there the user's message is last, so no "cut off" prompt follows it.
func TestContinueAfterFailedWrite(test *testing.T) {
	var sentMessages []Message

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if serveTestSideCalls(response, request) {
			return
		}

		var body struct {
			Messages []Message `json:"messages"`
		}

		json.NewDecoder(request.Body).Decode(&body)
		sentMessages = body.Messages
		fmt.Fprint(response, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	agent := NewAgent(&Client{BaseURL: server.URL}, directory, "prompt", session, nil, func(Event) {})
	agent.record(Record{Message: Message{Role: "user", Content: "question"}})

	fullDisk, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)

	if err != nil {
		test.Skip("no /dev/full:", err)
	}

	defer fullDisk.Close()

	sessionFile := session.file
	session.file = fullDisk
	agent.record(Record{Message: Message{Role: "assistant", Content: "an answer that was lost"}})
	session.file = sessionFile

	if err := agent.Continue(test.Context(), Toggles{}); err != nil {
		test.Fatal(err)
	}

	if len(sentMessages) != 2 || sentMessages[1].Role != "user" || sentMessages[1].Content != "question" {
		test.Errorf("sent %+v", sentMessages)
	}
}
