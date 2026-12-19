package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Build hands a brief to Research, which asks first; Research's turn runs
// at once, and its findings go back to Build without asking. Each profile
// keeps its own session, and the brief is a handoff record.
func TestSwitchRunsTheOtherProfile(test *testing.T) {
	var mutex sync.Mutex
	var systemPrompts []string

	replies := []string{
		`{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"focus__switch","arguments":"{\"message\":\"How does the cache expire?\"}"}}]}`,
		`{"tool_calls":[{"index":0,"id":"call_2","type":"function","function":{"name":"focus__switch","arguments":"{\"message\":\"It expires after a day.\"}"}}]}`,
		`{"content":"Done: the findings are in."}`,
	}

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if serveTestSideCalls(response, request) {
			return
		}

		var body struct {
			Messages []Message `json:"messages"`
		}

		json.NewDecoder(request.Body).Decode(&body)

		mutex.Lock()
		systemPrompts = append(systemPrompts, body.Messages[0].Content)
		reply := replies[len(systemPrompts)-1]
		mutex.Unlock()

		fmt.Fprintf(response, "data: {\"choices\":[{\"delta\":%s}]}\n\ndata: [DONE]\n\n", reply)
	}))
	defer server.Close()

	directory := test.TempDir()
	client := &Client{BaseURL: server.URL}
	app := &App{directory: directory, hub: NewHub(""), client: client, agents: map[string]*Agent{}}
	app.config.Profiles = ProfilesConfig{}.withDefaults()

	var approvalNotes []string
	sessions, sessionRecords, err := openProfileSessions(directory)

	if err != nil {
		test.Fatal(err)
	}

	for _, profile := range profileNames {
		app.agents[profile] = newProfileAgent(profile, client, directory, sessions[profile], sessionRecords[profile], func(event Event) {
			if event.Type == "approval_request" {
				approvalNotes = append(approvalNotes, event.Note)
				answerWhenAsked(test.Context(), app.agents[profile], event.ID, true)
			}
		})

		app.agents[profile].contextSize = 100_000
		app.agents[profile].SetTrusted(true)
	}

	app.agents[buildProfile].other = app.agents[researchProfile]
	app.agents[researchProfile].other = app.agents[buildProfile]
	app.agent = app.agents[buildProfile]
	app.active.Store(&app.config.Profiles.Active)

	app.runTurns(test.Context(), Toggles{}, func(ctx context.Context, toggles Toggles) {
		app.agent.Send(ctx, "Let's research the cache first", nil, toggles)
	})

	if app.agent.profile != buildProfile || app.config.Profiles.Active != buildProfile {
		test.Errorf("ended in %s", app.agent.profile)
	}

	if len(approvalNotes) != 1 || !strings.Contains(approvalNotes[0], "Research") {
		test.Errorf("approvals %q: only the switch to Research asks", approvalNotes)
	}

	if len(systemPrompts) != 3 || !strings.Contains(systemPrompts[1], "Research profile") || strings.Contains(systemPrompts[2], "Research profile") {
		test.Fatalf("%d requests, or the wrong prompts", len(systemPrompts))
	}

	research := app.agents[researchProfile].Records()

	if len(research) == 0 || research[0].Handoff != buildProfile || !strings.Contains(research[0].Content, "How does the cache expire?") {
		test.Errorf("research starts with %+v", research)
	}

	build := app.agents[buildProfile].Records()
	var findings *Record

	for position := range build {
		if build[position].Handoff == researchProfile {
			findings = &build[position]
		}
	}

	if findings == nil || !strings.Contains(findings.Content, "It expires after a day.") {
		test.Errorf("build has no findings: %+v", build)
	}

	// The findings count as one of Build's messages, after the user's
	// message and the switch, and before the answer.
	if app.agents[buildProfile].messageCount.Load() != 4 {
		test.Errorf("build counts %d messages", app.agents[buildProfile].messageCount.Load())
	}
}

// answerWhenAsked answers an approval once the agent waits for it. The
// request is sent before the agent waits, and Approve drops an answer
// that comes before then, which would leave the test hanging.
func answerWhenAsked(ctx context.Context, agent *Agent, callID string, isAllowed bool) {
	go func() {
		select {
		case agent.approvals <- approval{callID: callID, isAllowed: isAllowed}:
		case <-ctx.Done():
		}
	}()
}

// A subagent cannot switch, and a refused switch leaves the profile as it was.
func TestSwitchRefusals(test *testing.T) {
	var agent *Agent

	agent = newProfileAgent(buildProfile, nil, test.TempDir(), nil, nil, func(event Event) {
		if event.Type == "approval_request" {
			answerWhenAsked(test.Context(), agent, event.ID, false)
		}
	})

	agent.SetTrusted(true)
	call := ToolCall{ID: "call_1", Name: switchToolName, Arguments: `{"message":"brief"}`}

	if result := agent.runSwitch(test.Context(), call, "call_0"); !strings.Contains(result, "subagent cannot switch") {
		test.Errorf("subagent switch: %s", result)
	}

	if result := agent.runSwitch(test.Context(), ToolCall{ID: "call_2", Name: switchToolName, Arguments: `{"message":"  "}`}, ""); !strings.Contains(result, "message is required") {
		test.Errorf("empty message: %s", result)
	}

	if result := agent.runSwitch(test.Context(), call, ""); !strings.Contains(result, "focus__subagent") || agent.pendingSwitch.Load() != nil {
		test.Errorf("denied switch: %s", result)
	}
}

// Turning a server on or off is not a change to the list that
// asks to trust it again.
func TestServersEntryIgnoresEnabled(test *testing.T) {
	trust := newMachineTrust(test.TempDir())
	isOn := true
	_, withFlag := trust.serversEntry(map[string]MCPServerConfig{"docs": {URL: "http://localhost:1", Enabled: &isOn}})
	_, withoutFlag := trust.serversEntry(map[string]MCPServerConfig{"docs": {URL: "http://localhost:1"}})

	if withFlag != withoutFlag {
		test.Error("the servers entry changes with a server's on or off")
	}
}

// A switch left by a stopped turn does not run after a later one.
func TestStoppedSwitchIsDropped(test *testing.T) {
	agent := newProfileAgent(buildProfile, nil, test.TempDir(), nil, nil, func(Event) {})
	app := &App{agent: agent, agents: map[string]*Agent{buildProfile: agent}}
	stoppedCtx, cancel := context.WithCancel(test.Context())
	cancel()

	app.runTurns(stoppedCtx, Toggles{}, func(context.Context, Toggles) {
		agent.pendingSwitch.Store(&switchRequest{from: buildProfile, message: "brief"})
	})

	if agent.pendingSwitch.Load() != nil {
		test.Error("a stopped turn's switch is still waiting")
	}
}

// A server with one slot keeps both conversations in it.
func TestResearchSlot(test *testing.T) {
	agent := newProfileAgent(researchProfile, nil, test.TempDir(), nil, nil, func(Event) {})

	for slotCount, slot := range map[int]int{0: mainSlot, 1: mainSlot, 2: subagentSlot, 4: researchSlot} {
		agent.slotCount = slotCount

		if agent.conversationSlot() != slot {
			test.Errorf("%d slots: slot %d", slotCount, agent.conversationSlot())
		}
	}
}
