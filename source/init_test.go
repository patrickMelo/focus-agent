package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestRequireInitialized(test *testing.T) {
	app := &App{}
	handler := app.requireInitialized(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.WriteHeader(http.StatusNoContent)
	}))

	answer := func(method, path string) int {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(method, path, nil))

		return recorder.Code
	}

	if answer("POST", "/send") != http.StatusConflict || answer("POST", "/appearance") != http.StatusConflict {
		test.Error("a change was let through before the folder was initialized")
	}

	if answer("GET", "/events") != http.StatusNoContent || answer("POST", "/init") != http.StatusNoContent {
		test.Error("reading, or initializing, was refused")
	}

	app.isInitialized = true

	if answer("POST", "/send") != http.StatusNoContent {
		test.Error("a change was refused after the folder was initialized")
	}
}

func TestModelHealth(test *testing.T) {
	answers := map[int]string{200: `{"status":"ok"}`, 503: `{"error":{"code":503,"message":"Loading model"}}`, 500: "broken", 404: "no such page"}
	expected := map[int]string{200: "ready", 503: "loading", 500: "failing", 404: "ready"}

	client := &Client{}

	for statusCode, body := range answers {
		server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			response.WriteHeader(statusCode)
			response.Write([]byte(body))
		}))

		client.SetAddress(server.URL)

		if state := client.Health(test.Context()).State; state != expected[statusCode] {
			test.Errorf("a %d answer gave %q, want %q", statusCode, state, expected[statusCode])
		}

		server.Close()
	}

	if state := client.Health(test.Context()).State; state != "unreachable" {
		test.Errorf("a closed server gave %q", state)
	}
}

// /props says whether the model sleeps and whether its template takes
// tools; a server that does not say about tools is not warned about, and
// one that names no model gets no name.
func TestServerInfoSleepAndTools(test *testing.T) {
	testCases := []struct {
		props      string
		isSleeping bool
		lacksTools bool
		modelName  string
	}{
		{`{"model_alias":"m","is_sleeping":true,"chat_template_caps":{"supports_tools":false}}`, true, true, "m"},
		{`{"model_alias":"m","chat_template_caps":{"supports_tools":true}}`, false, false, "m"},
		{`{"model_alias":"m"}`, false, false, "m"},
		{`{}`, false, false, ""},
	}

	for _, testCase := range testCases {
		server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			response.Write([]byte(testCase.props))
		}))

		info, err := (&Client{BaseURL: server.URL}).ServerInfo(test.Context())
		server.Close()

		if err != nil || info.IsSleeping != testCase.isSleeping || info.LacksTools != testCase.lacksTools || info.ModelName != testCase.modelName {
			test.Errorf("%s: %+v, %v", testCase.props, info, err)
		}
	}
}

// The breakdown takes the server's count for a part whose text it counted,
// and estimates a part that changed since.
func TestContextPartsUseCounts(test *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		serveTestSideCalls(response, request)
	}))
	defer server.Close()

	agent := NewAgent(&Client{BaseURL: server.URL}, test.TempDir(), "a system prompt of some length", nil, nil, func(Event) {})
	agent.count.tokens = 5000
	agent.count.bytes = 10000
	agent.countPromptParts(test.Context())

	parts := agent.contextParts()

	if parts == nil || !slices.Contains(parts.Counted, "system_prompt") || parts.SystemPrompt != len(agent.systemPrompt)/4 {
		test.Fatalf("parts %+v", parts)
	}

	agent.systemPrompt += " and more"

	if parts := agent.contextParts(); slices.Contains(parts.Counted, "system_prompt") {
		test.Errorf("a changed prompt still counted: %+v", parts)
	}
}

// /props names the model's file, quantization, build, vision and the
// reasoning levels its template takes, less the ones it rejects.
func TestServerInfoDetails(test *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Write([]byte(`{"model_path":"/m/Qwen-4B-Q4_0.gguf","model_ftype":"Q4_0","build_info":"b1-abc","modalities":{"vision":true},
			"chat_template_caps":{"supports_reasoning_effort":true,"reasoning_effort_levels":["low","medium","high"],"reasoning_effort_rejected":["medium"]}}`))
	}))
	defer server.Close()

	info, err := (&Client{BaseURL: server.URL}).ServerInfo(test.Context())

	if err != nil || info.ModelName != "Qwen-4B-Q4_0.gguf" || info.ModelType != "Q4_0" || info.Build != "b1-abc" || !info.CanSee || !slices.Equal(info.EffortLevels, []string{"low", "high"}) {
		test.Errorf("%+v, %v", info, err)
	}
}

// The saved level goes to the model when its template takes it, and the
// first level the server lists when not.
func TestReasoningEffortSentWhenTaken(test *testing.T) {
	var sentArguments []map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		var body struct {
			Arguments map[string]any `json:"chat_template_kwargs"`
		}

		json.NewDecoder(request.Body).Decode(&body)

		if request.URL.Path == "/v1/chat/completions" {
			sentArguments = append(sentArguments, body.Arguments)
		}

		response.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer server.Close()

	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	agent := NewAgent(&Client{BaseURL: server.URL}, directory, "prompt", session, nil, func(Event) {})
	agent.contextSize = 4096
	agent.effortLevels = []string{"low", "high"}

	agent.Send(test.Context(), "one", nil, Toggles{Thinking: true, ReasoningEffort: "high"})
	agent.Send(test.Context(), "two", nil, Toggles{Thinking: true, ReasoningEffort: "max"})

	// Some templates refuse a level with thinking off.
	agent.Send(test.Context(), "three", nil, Toggles{ReasoningEffort: "high"})

	if len(sentArguments) != 3 {
		test.Fatalf("sent %v", sentArguments)
	}

	_, isSentWithoutThinking := sentArguments[2]["reasoning_effort"]

	if sentArguments[0]["reasoning_effort"] != "high" || sentArguments[1]["reasoning_effort"] != "low" || isSentWithoutThinking {
		test.Errorf("sent %v", sentArguments)
	}
}

// With one slot, the main conversation's cache is saved before a subagent
// and restored after it; a server that cannot save is not asked again.
func TestSaveMainCache(test *testing.T) {
	var requests []string
	canSave := true

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests = append(requests, request.URL.Path+"?"+request.URL.RawQuery)

		if !canSave {
			response.WriteHeader(http.StatusNotImplemented)
		}
	}))
	defer server.Close()

	agent := NewAgent(&Client{BaseURL: server.URL}, test.TempDir(), "prompt", nil, nil, func(Event) {})
	agent.slotCount = 1

	agent.saveMainCache(test.Context())()

	if len(requests) != 2 || requests[0] != "/slots/0?action=save" || requests[1] != "/slots/0?action=restore" {
		test.Fatalf("requests %v", requests)
	}

	canSave = false
	requests = nil
	agent.saveMainCache(test.Context())()
	agent.saveMainCache(test.Context())()

	// The refused save is followed by one probe that confirms it, then
	// nothing more.
	if len(requests) != 2 || requests[0] != "/slots/0?action=save" || requests[1] != "/slots/0?action=restore" {
		test.Errorf("asked %d times after a refusal: %v", len(requests), requests)
	}
}

// 400 to a refused file name means the server saves slots, 501 that it
// was started without --slot-save-path; anything else is unknown.
func TestCanSaveSlots(test *testing.T) {
	for status, want := range map[int][2]bool{400: {true, true}, 501: {false, true}, 404: {false, false}} {
		server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			response.WriteHeader(status)
		}))

		canSave, isKnown := (&Client{BaseURL: server.URL}).CanSaveSlots(test.Context())
		server.Close()

		if canSave != want[0] || isKnown != want[1] {
			test.Errorf("status %d: got %v, %v", status, canSave, isKnown)
		}
	}
}

// Focus asks for llama.cpp's prompt progress and passes each step on before
// the reply's text.
func TestChatPassesPromptProgress(test *testing.T) {
	askedForProgress := false

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		var body map[string]any

		json.NewDecoder(request.Body).Decode(&body)
		askedForProgress = body["return_progress"] == true

		response.Write([]byte("data: {\"choices\":[],\"prompt_progress\":{\"total\":4000,\"cache\":1000,\"processed\":3048}}\n\n" +
			"data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer server.Close()

	var deltas []Delta

	_, _, err := (&Client{BaseURL: server.URL}).Chat(test.Context(), Request{}, func(delta Delta) {
		deltas = append(deltas, delta)
	})

	if err != nil || !askedForProgress || len(deltas) != 2 || deltas[0].Progress == nil || *deltas[0].Progress != (PromptProgress{Total: 4000, Cached: 1000, Processed: 3048}) || deltas[1].Text != "ok" {
		test.Errorf("asked %v, deltas %+v, %v", askedForProgress, deltas, err)
	}
}

// A subagent's reading progress reaches the page marked with its call, and
// then what it does, once each time that changes; its reasoning's text is
// not sent: the run keeps it.
func TestSubagentDeltasPassProgress(test *testing.T) {
	var events []Event

	agent := NewAgent(&Client{}, test.TempDir(), "prompt", nil, nil, func(event Event) {
		events = append(events, event)
	})

	handle := agent.deltaHandler("call1", false)

	handle(Delta{Progress: &PromptProgress{Total: 3000, Processed: 1000}})
	handle(Delta{Reasoning: true, Text: "hmm"})
	handle(Delta{Reasoning: true, Text: " more"})
	handle(Delta{ToolName: "focus__read"})

	if len(events) != 3 || events[0].Type != "progress" || events[0].Parent != "call1" || events[0].Progress.Processed != 1000 {
		test.Fatalf("events %+v", events)
	}

	if events[1].Type != "reasoning" || events[1].Text != "" || events[1].Parent != "call1" || events[2].Type != "tool_writing" || events[2].Tool != "focus__read" {
		test.Errorf("activity events %+v", events[1:])
	}
}

// A model server restarted with another context size between two turns is
// noticed by the next one, and only a new model is reported to the page.
func TestServerRestartUpdatesContextSize(test *testing.T) {
	contextSize := 4096

	modelServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/props" {
			fmt.Fprintf(response, `{"model_alias":"fake","total_slots":1,"default_generation_settings":{"n_ctx":%d}}`, contextSize)
			return
		}

		http.NotFound(response, request)
	}))
	defer modelServer.Close()

	var modelEvents int
	agent := NewAgent(&Client{BaseURL: modelServer.URL}, test.TempDir(), "prompt", nil, nil, func(event Event) {
		if event.Type == "model" {
			modelEvents++
		}
	})

	agent.prepareRun(test.Context())
	agent.cannotSaveSlot = true
	contextSize = 65536
	agent.prepareRun(test.Context())

	if agent.contextSize != 65536 {
		test.Errorf("context size %d, want 65536", agent.contextSize)
	}

	if agent.cannotSaveSlot {
		test.Error("a restarted server is not asked again whether it can save a slot")
	}

	if modelEvents != 1 {
		test.Errorf("%d model events, want 1", modelEvents)
	}
}

// Pointed at another server running a model of the same name, the watcher
// asks again whether slots can be saved, as the new server may not.
func TestSlotSavingAskedAgainOnNewAddress(test *testing.T) {
	newServer := func(slotStatus int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			switch request.URL.Path {
			case "/props":
				response.Write([]byte(`{"model_alias":"same"}`))
			case "/slots/0":
				response.WriteHeader(slotStatus)
			}
		}))
	}

	savingServer := newServer(http.StatusBadRequest)
	defer savingServer.Close()

	plainServer := newServer(http.StatusNotImplemented)
	defer plainServer.Close()

	app := &App{client: &Client{BaseURL: savingServer.URL}, hub: NewHub(""), modelCheckNudge: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(test.Context())
	defer cancel()

	go app.watchModelServer(ctx)

	waitForSlotSaving := func(serverURL string, want bool) {
		deadline := time.Now().Add(5 * time.Second)

		for time.Now().Before(deadline) {
			app.mutex.Lock()
			status := app.modelStatus
			app.mutex.Unlock()

			if status.ServerURL == serverURL && status.Model != nil && status.Model.CanSaveSlots != nil && *status.Model.CanSaveSlots == want {
				return
			}

			time.Sleep(10 * time.Millisecond)
		}

		test.Fatalf("slot saving never showed %v for %s", want, serverURL)
	}

	waitForSlotSaving(savingServer.URL, true)

	app.client.SetAddress(plainServer.URL)
	app.checkModelSoon()

	waitForSlotSaving(plainServer.URL, false)
}
