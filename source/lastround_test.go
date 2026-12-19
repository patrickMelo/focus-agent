package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The last model call a turn may make is asked for an answer, once, and
// the note is not kept in the history.
func TestLastRoundAsksForAnswer(test *testing.T) {
	var lastMessages []string

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if serveTestSideCalls(response, request) {
			return
		}

		var body struct {
			Messages []Message `json:"messages"`
		}

		json.NewDecoder(request.Body).Decode(&body)
		lastMessages = append(lastMessages, body.Messages[len(body.Messages)-1].Content)

		delta := fmt.Sprintf(`{"tool_calls":[{"index":0,"id":"c%d","function":{"name":"focus__list","arguments":"{}"}}]}`, len(lastMessages))

		if len(lastMessages) == 3 {
			delta = `{"content":"Here is what I found."}`
		}

		fmt.Fprintf(response, "data: {\"choices\":[{\"delta\":%s}]}\n\ndata: [DONE]\n\n", delta)
	}))
	defer server.Close()

	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	agent := NewAgent(&Client{BaseURL: server.URL}, directory, "prompt", session, nil, func(Event) {})
	agent.contextSize = 100_000
	useMaxRounds(test, 3)

	if err := agent.Send(test.Context(), "look around", nil, Toggles{}); err != nil {
		test.Fatal(err)
	}

	if len(lastMessages) != 3 || lastMessages[1] == lastRoundNote || lastMessages[2] != lastRoundNote {
		test.Fatalf("last messages %q", lastMessages)
	}

	for _, message := range agent.history {
		if message.Content == lastRoundNote {
			test.Error("the note was kept in the history")
		}
	}
}

// Near the full context, the model is told to read less while its turn
// grows, and to answer once compaction cannot free enough.
func TestTurnNote(test *testing.T) {
	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	older := []Record{textRecord("user", "earlier question"), textRecord("assistant", strings.Repeat("a", 2000))}
	agent := NewAgent(&Client{}, directory, "prompt", session, older, func(Event) {})
	agent.contextSize = 20_000
	useMaxRounds(test, 50)

	// One token a byte, as counted for the conversation as it is.
	agent.count.bytes = promptBytes(agent.fullSystemPrompt(), agent.history, agent.offeredTools())
	agent.count.tokens = agent.count.bytes

	if note := agent.turnNote(0); note != "" {
		test.Errorf("a small turn got %q", note)
	}

	agent.record(textRecord("user", "read everything"))
	agent.record(textRecord("tool", strings.Repeat("b", 11_000)))

	// The turn is over half the context; the whole is still below the
	// compaction threshold.
	if note := agent.turnNote(1); note != turnContextNote {
		test.Errorf("a turn over half the context got %q", note)
	}

	agent.record(textRecord("tool", strings.Repeat("c", 3000)))

	if note := agent.turnNote(2); note != contextFullNote {
		test.Errorf("a context past the compaction threshold got %q", note)
	}

	if note := agent.turnNote(49); note != lastRoundNote {
		test.Errorf("the last call got %q", note)
	}
}

// useMaxRounds sets the model calls a turn may make for one test.
func useMaxRounds(test *testing.T, maxRounds int) {
	limits := defaultLimits()
	limits.MaxRounds = maxRounds
	setLimits(limits)
	test.Cleanup(func() { setLimits(defaultLimits()) })
}

// The count of a prompt sent with a note holds the note's size, as the
// server's count holds its tokens.
func TestCountHoldsTheNote(test *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		fmt.Fprint(response, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	agent := NewAgent(&Client{BaseURL: server.URL}, test.TempDir(), "prompt", nil, nil, func(Event) {})
	history := []Message{{Role: "user", Content: "question"}}
	count := &tokenCount{}

	run := &modelRun{
		maxRounds:    func() int { return 1 },
		systemPrompt: func() string { return "system" },
		tools:        func() []json.RawMessage { return nil },
		history:      func() []Message { return history },
		keep:         func(Record) {},
		count:        count,
	}

	note := "Note from Focus: a note."

	if _, _, err := agent.modelCall(test.Context(), run, 0, note); err != nil {
		test.Fatal(err)
	}

	if want := promptBytes("system", history, nil) + len(note); count.bytes != want {
		test.Errorf("counted %d bytes, want %d", count.bytes, want)
	}
}

// A call quoted in fenced code is part of an answer; a reply that is only
// such a block, or writes a call outside one, slipped.
func TestCallMarkersInFencedCode(test *testing.T) {
	for _, testCase := range []struct {
		content string
		slip    string
	}{
		{"The log shows:\n\n```\n<function=focus__read>\n```\n\nSo the call was written as text.", ""},
		{"```json\n{\"name\": \"focus__read\", \"arguments\": {\"path\": \"a.go\"}}\n```", slipCallAsText},
		{"Reading it.\n<tool_call>{\"name\": \"focus__read\"}</tool_call>", slipCallAsText},
	} {
		if slip := replySlip(Message{Content: testCase.content}, ""); slip != testCase.slip {
			test.Errorf("%q: slip %q, want %q", testCase.content, slip, testCase.slip)
		}
	}
}
