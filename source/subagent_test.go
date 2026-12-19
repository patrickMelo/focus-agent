package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakeSlotServer plays a model server with four slots: the main model hands
// a task to a subagent, which reads a file and answers.
func fakeSlotServer(slotsSeen map[string][]int, mutex *sync.Mutex) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/props" {
			fmt.Fprint(response, `{"model_alias":"fake","total_slots":4,"default_generation_settings":{"n_ctx":65536}}`)
			return
		}

		if serveTestSideCalls(response, request) {
			return
		}

		var body struct {
			Messages []Message `json:"messages"`
			Slot     *int      `json:"id_slot"`
		}

		json.NewDecoder(request.Body).Decode(&body)

		isSubagent := strings.HasPrefix(body.Messages[0].Content, "You are a subagent")
		toolResults := 0

		for _, message := range body.Messages {
			if message.Role == "tool" {
				toolResults++
			}
		}

		conversation := "main"

		if isSubagent {
			conversation = "subagent"
		}

		mutex.Lock()
		slotsSeen[conversation] = append(slotsSeen[conversation], *body.Slot)
		mutex.Unlock()

		var delta string

		switch {
		case isSubagent && toolResults == 0:
			delta = `{"tool_calls":[{"index":0,"id":"call1","function":{"name":"focus__read","arguments":"{\"path\":\"notes.txt\"}"}}]}`
		case isSubagent:
			delta = `{"content":"foo is on line 2 of notes.txt."}`
		case toolResults == 0:
			delta = `{"tool_calls":[{"index":0,"id":"call1","function":{"name":"focus__subagent","arguments":"{\"task\":\"Find foo in notes.txt.\"}"}}]}`
		default:
			delta = `{"content":"Main: ` + body.Messages[len(body.Messages)-1].Content + `"}`
		}

		fmt.Fprintf(response, "data: {\"choices\":[{\"delta\":%s}]}\n\ndata: [DONE]\n\n", delta)
	}))
}

func TestSubagent(test *testing.T) {
	directory := test.TempDir()
	writeTestFile(test, directory, "notes.txt", "alpha\nfoo\n")

	slotsSeen := map[string][]int{}
	var mutex sync.Mutex
	modelServer := fakeSlotServer(slotsSeen, &mutex)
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

	// The main conversation sees the call and its answer, never the
	// subagent's own steps.
	finalMessage := agent.history[len(agent.history)-1]

	if len(agent.history) != 4 || finalMessage.Content != "Main: foo is on line 2 of notes.txt." {
		test.Errorf("main history: %+v", agent.history)
	}

	mutex.Lock()
	mainSlots, subagentSlots := slotsSeen["main"], slotsSeen["subagent"]
	mutex.Unlock()

	if len(mainSlots) != 2 || mainSlots[0] != mainSlot || len(subagentSlots) != 2 || subagentSlots[0] != subagentSlot {
		test.Errorf("slots: main %v, subagent %v", mainSlots, subagentSlots)
	}

	// The page shows the subagent's read inside the subagent's card, with an
	// id of its own.
	var nestedCall *Event

	for position := range events {
		if events[position].Type == "tool_call" && events[position].Parent == "call1" {
			nestedCall = &events[position]
		}
	}

	if nestedCall == nil || nestedCall.Tool != "focus__read" || nestedCall.ID == "call1" {
		test.Fatalf("nested call event: %+v", nestedCall)
	}

	// A reload keeps both: the steps for the page, the history without them.
	_, storedRecords, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	storedHistory, _ := buildHistory(storedRecords)
	replayedNested := 0

	for _, event := range eventsFromRecords(storedRecords) {
		if event.Parent == "call1" {
			replayedNested++
		}

		if event.Type == "user" && event.Text != "where is foo?" {
			test.Errorf("the brief was replayed as a user message: %q", event.Text)
		}
	}

	if unanswered := unansweredCalls(storedRecords); len(storedHistory) != 4 || replayedNested != 2 || len(unanswered) != 0 {
		test.Errorf("after reload: %d history messages, %d nested events, unanswered calls %+v", len(storedHistory), replayedNested, unanswered)
	}

	// A rewind counts only the user's own messages, not the subagent's
	// brief.
	if _, err := agent.Rewind(1); !errors.Is(err, errNoSuchMessage) {
		test.Errorf("rewind to the brief: %v", err)
	}

	if remaining, err := agent.Rewind(0); err != nil || len(remaining) != 0 {
		test.Errorf("rewind to the first message left %d records: %v", len(remaining), err)
	}
}

func TestSubagentSharedSlot(test *testing.T) {
	agent := &Agent{slotCount: 1}

	if request := agent.newRequest(nil, nil, Toggles{}, mainSlot); request.IsSlotPinned || agent.hasOwnSlot() {
		test.Error("one slot was pinned")
	}

	agent.slotCount = 4

	if request := agent.newRequest(nil, nil, Toggles{}, subagentSlot); !request.IsSlotPinned || request.Slot != subagentSlot {
		test.Error("the subagent was not pinned to its slot")
	}
}

func TestSubagentToolsAndTrust(test *testing.T) {
	agent := NewAgent(nil, test.TempDir(), "prompt", nil, nil, func(Event) {})
	agent.SetTrusted(true)

	toolNames := func(schemas []json.RawMessage) []string {
		var names []string

		for _, schema := range schemas {
			names = append(names, schemaToolName(schema))
		}

		return names
	}

	mainTools, subagentTools := toolNames(agent.offeredTools()), toolNames(agent.subagentTools())

	if !slices.Contains(mainTools, subagentToolName) || !slices.Contains(mainTools, switchToolName) {
		test.Errorf("a trusted folder offers %v", mainTools)
	}

	if !slices.Contains(subagentTools, "focus__read") || slices.Contains(subagentTools, subagentToolName) || slices.Contains(subagentTools, switchToolName) {
		test.Errorf("a subagent gets %v", subagentTools)
	}

	agent.SetTrusted(false)

	if agent.isToolAllowed(subagentToolName) {
		test.Error("an untrusted folder allows subagent")
	}
}

func TestLoadedCountSkipsReasoningAndSubagents(test *testing.T) {
	records := []Record{
		{Message: Message{Role: "user", Content: "question"}},
		{Message: Message{Role: "assistant", Content: "", ToolCalls: []ToolCall{{ID: "call1", Name: "focus__subagent", Arguments: `{"task":"t"}`}}}, Usage: &Usage{PromptTokens: 100, CompletionTokens: 5000}},
		{Message: Message{Role: "user", Content: "t"}, Parent: "call1"},
		{Message: Message{Role: "assistant", Content: "found"}, Usage: &Usage{PromptTokens: 40000}, Parent: "call1"},
	}

	agent := NewAgent(&Client{}, test.TempDir(), "prompt", nil, records, func(Event) {})

	if agent.count.tokens != 100 || agent.loadedCountRecord != 1 {
		test.Errorf("loaded count %d from record %d, want the main reply's prompt alone", agent.count.tokens, agent.loadedCountRecord)
	}
}

// serveTestSideCalls answers what a fake model server is asked besides
// chat, and reports whether the request was one: /tokenize, one token for
// every four bytes, and /props, which such a server does not have, so the
// context size a test set stays.
func serveTestSideCalls(response http.ResponseWriter, request *http.Request) bool {
	if request.URL.Path == "/props" {
		http.NotFound(response, request)
		return true
	}

	// A single-slot server saves and restores the main cache around a
	// subagent.
	if strings.HasPrefix(request.URL.Path, "/slots/") {
		return true
	}

	if request.URL.Path != "/tokenize" {
		return false
	}

	var body struct {
		Content string `json:"content"`
	}

	json.NewDecoder(request.Body).Decode(&body)
	json.NewEncoder(response).Encode(map[string]any{"tokens": make([]int, len(body.Content)/4)})

	return true
}

// A subagent whose records cannot be saved stops the main turn with the
// session error, not as if the user had denied a call.
func TestSubagentStopsAfterAFailedWrite(test *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if serveTestSideCalls(response, request) {
			return
		}

		fmt.Fprint(response, "data: {\"choices\":[{\"delta\":{\"content\":\"found it\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	agent := NewAgent(&Client{BaseURL: server.URL}, test.TempDir(), "prompt", nil, nil, func(Event) {})
	agent.sessionError = errors.New("disk full")

	result, keepsGoing := agent.runSubagent(test.Context(), ToolCall{ID: "call1", Name: subagentToolName, Arguments: `{"task":"Find foo."}`})

	if keepsGoing || !strings.Contains(result, "could not be written") {
		test.Errorf("result %q, keeps going %v", result, keepsGoing)
	}
}

// A save that fails for another reason than the server's refusal, such as
// a timeout, leaves saving on: the server is asked, and says it can save.
func TestFailedSaveAsksBeforeTurningSavingOff(test *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Query().Get("action") == "save" {
			response.WriteHeader(http.StatusInternalServerError)
			return
		}

		// The probe's file name is refused: the server saves slots.
		response.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()

	agent := NewAgent(&Client{BaseURL: server.URL}, test.TempDir(), "prompt", nil, nil, func(Event) {})
	agent.slotCount = 1
	agent.saveMainCache(test.Context())()

	if agent.cannotSaveSlot {
		test.Error("a failed save turned saving off although the server can save")
	}
}
