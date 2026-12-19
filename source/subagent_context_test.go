package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// A subagent whose context fills hears so at half, and near the end is asked
// for its answer, so the main agent still gets a report. Its tools stay in
// that request, so the server need not read the conversation again.
func TestSubagentManagesItsContext(test *testing.T) {
	directory := test.TempDir()
	writeTestFile(test, directory, "notes.txt", "alpha\nfoo\n")

	type subagentRequest struct {
		Messages []Message         `json:"messages"`
		Tools    []json.RawMessage `json:"tools"`
	}

	var mutex sync.Mutex
	var subagentRequests []subagentRequest
	var slotActions []string

	modelServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/props" {
			fmt.Fprint(response, `{"model_alias":"fake","total_slots":1,"default_generation_settings":{"n_ctx":1000}}`)
			return
		}

		if strings.HasPrefix(request.URL.Path, "/slots/") {
			mutex.Lock()
			slotActions = append(slotActions, request.URL.Query().Get("action"))
			mutex.Unlock()
		}

		if serveTestSideCalls(response, request) {
			return
		}

		var body subagentRequest

		if err := json.NewDecoder(request.Body).Decode(&body); err != nil || len(body.Messages) == 0 {
			http.Error(response, "not a chat request", http.StatusBadRequest)
			return
		}

		isSubagent := strings.HasPrefix(body.Messages[0].Content, "You are a subagent")
		toolResults := 0

		for _, message := range body.Messages {
			if message.Role == "tool" {
				toolResults++
			}
		}

		var delta string
		promptTokens := 100

		switch {
		case isSubagent:
			mutex.Lock()
			subagentRequests = append(subagentRequests, body)
			mutex.Unlock()

			// Each read fills the context further: 60%, then 90%.
			switch {
			case body.Messages[len(body.Messages)-1].Content == subagentFinishNote:
				delta = `{"content":"foo is on line 2, but I could not check the rest."}`
			case toolResults == 0:
				delta = `{"tool_calls":[{"index":0,"id":"a","function":{"name":"focus__read","arguments":"{\"path\":\"notes.txt\"}"}}]}`
				promptTokens = 600
			default:
				delta = `{"tool_calls":[{"index":0,"id":"b","function":{"name":"focus__read","arguments":"{\"path\":\"notes.txt\"}"}}]}`
				promptTokens = 900
			}

		case toolResults == 0:
			delta = `{"tool_calls":[{"index":0,"id":"call1","function":{"name":"focus__subagent","arguments":"{\"task\":\"Find foo.\"}"}}]}`

		default:
			delta = `{"content":"done"}`
		}

		fmt.Fprintf(response, "data: {\"choices\":[{\"delta\":%s}]}\n\n", delta)
		fmt.Fprintf(response, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":10}}\n\ndata: [DONE]\n\n", promptTokens)
	}))
	defer modelServer.Close()

	session, records, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	var events []Event
	agent := NewAgent(&Client{BaseURL: modelServer.URL}, directory, "main prompt", session, records, func(event Event) { events = append(events, event) })
	agent.SetTrusted(true)

	if err := agent.Send(context.Background(), "where is foo?", nil, Toggles{}); err != nil {
		test.Fatal(err)
	}

	mutex.Lock()
	defer mutex.Unlock()

	if len(subagentRequests) != 3 {
		test.Fatalf("got %d subagent requests, want 3", len(subagentRequests))
	}

	// The only slot's main cache is put aside for the subagent and back.
	if strings.Join(slotActions, ",") != "save,restore" {
		test.Errorf("slot actions %v, want save, restore", slotActions)
	}

	// The second request carries the note for half the context.
	secondMessages := subagentRequests[1].Messages

	if last := secondMessages[len(secondMessages)-1]; last.Role != "user" || !strings.Contains(last.Content, "half of your context") {
		test.Errorf("second request ends with %+v", last)
	}

	// The last keeps the tools and asks for the answer.
	finalRequest := subagentRequests[2]

	if len(finalRequest.Tools) == 0 || finalRequest.Messages[len(finalRequest.Messages)-1].Content != subagentFinishNote {
		test.Errorf("final request: %d tools, last message %+v", len(finalRequest.Tools), finalRequest.Messages[len(finalRequest.Messages)-1])
	}

	want := "The subagent stopped because its context is almost full. Its last words:\n\nfoo is on line 2, but I could not check the rest."
	var subagentResult string

	for _, event := range events {
		if event.Type == "tool_result" && event.ID == "call1" {
			subagentResult = event.Text
		}
	}

	if subagentResult != want {
		test.Errorf("subagent result %q, want %q", subagentResult, want)
	}

	// The notes never reach the page as messages of the user.
	_, storedRecords, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	userMessages := 0

	for _, event := range eventsFromRecords(storedRecords) {
		if event.Type != "user" {
			continue
		}

		userMessages++

		if event.Text != "where is foo?" {
			test.Errorf("a note was replayed as a user message: %q", event.Text)
		}
	}

	if userMessages != 1 {
		test.Errorf("%d user messages replayed, want the one question", userMessages)
	}
}

// Past the compaction setting a subagent's old tool output is pruned, as the
// chat's is first, and it goes on: only a context still too full after that
// asks for its answer.
func TestSubagentPrunesBeforeWrappingUp(test *testing.T) {
	agent := NewAgent(&Client{}, test.TempDir(), "main prompt", nil, nil, func(Event) {})
	agent.contextSize = 100_000

	bigOutput := strings.Repeat("x", 20_000)
	var history []Message

	for position := range 4 {
		callID := fmt.Sprintf("read%d", position)
		history = append(history,
			Message{Role: "assistant", ToolCalls: []ToolCall{{ID: callID, Name: "focus__read", Arguments: `{"path":"big.txt"}`}}},
			Message{Role: "tool", ToolCallID: callID, Content: bigOutput},
		)
	}

	run := agent.subagentRun(ToolCall{ID: "call1"}, history)

	// The last count says the conversation fills 82% of the context.
	*run.count = tokenCount{tokens: 82_000, bytes: promptBytes(run.systemPrompt(), run.history(), run.tools())}

	note, err := run.makeRoom(context.Background(), 1)

	if err != nil {
		test.Fatalf("wrapped up instead of pruning: %v", err)
	}

	prunedResults := 0

	for _, message := range run.history() {
		if message.Content == prunedResult {
			prunedResults++
		}
	}

	// Half the output is gone, and with it the need for a note.
	if prunedResults != 2 || note != "" {
		test.Errorf("%d results pruned, note %q", prunedResults, note)
	}

	// Nothing more to prune, and still past the wrap-up mark: it must answer.
	*run.count = tokenCount{tokens: 90_000, bytes: promptBytes(run.systemPrompt(), run.history(), run.tools())}

	if _, err := run.makeRoom(context.Background(), 2); !errors.Is(err, errWrapUp) {
		test.Errorf("at 90%% with nothing to prune: %v", err)
	}
}
