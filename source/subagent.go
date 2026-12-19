package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// A subagent does one task in a conversation of its own, so that a broad
// search or a pile of files fills its context instead of the main one. It
// runs inside the main turn's call, with the same tools minus subagent and
// switch and the same approvals, and only its final reply goes back.

//go:embed prompts/subagent.md
var subagentInstruction string

const (
	subagentToolName = "focus__subagent"

	// The slots a model server with two or more of them keeps for each
	// conversation, so that neither evicts the other's cache.
	mainSlot     = 0
	subagentSlot = 1
	researchSlot = 2

	nestedSubagentResult = "Error: a subagent cannot start another subagent. Do the task yourself with your other tools."

	// Past this share of its context a subagent gets no more tools: one
	// last call asks for its answer, which needs room of its own.
	subagentWrapUpAt = 0.85

	// Saving or restoring a cache writes or reads a file of up to a few
	// gigabytes on the server's machine.
	slotSaveTimeout = 60 * time.Second

	// Said at either limit, the context or the number of calls.
	subagentFinishNote = "Note from Focus: you have to stop here. Do not call any tool: answer now with what you found, and say what you could not check."
)

// contextNotes tell a subagent how much of its context it has used, so it
// can plan its reading instead of being stopped mid-search. Like the main
// turn's notes, one goes with each call and is not kept.
var contextNotes = []struct {
	share float64
	text  string
}{
	{0.5, "Note from Focus: you have used half of your context. Read only what you still need for the task."},
	{0.75, "Note from Focus: you have used three quarters of your context. Finish soon: answer with what you have, unless one more read is essential."},
}

var subagentTool = Tool{
	Summary:  "Hands a task to a subagent with its own context; only its answer comes back.",
	Approval: "Its own tool calls ask as usual.",
	Name:     subagentToolName,
	Run: func(context.Context, string, json.RawMessage) (string, error) {
		return "", errors.New("focus__subagent runs only from a turn")
	},
	Schema: json.RawMessage(`{"type":"function","function":{
		"name":"focus__subagent",
		"description":"Hand a task to a subagent with an empty context, and get back only its answer. Use it for broad searches or reading many files when you need only the conclusion. It works alone, without the user, and has your tools but sees nothing of this conversation.",
		"parameters":{"type":"object","properties":{
			"task":{"type":"string","description":"The whole task: what to find or do, where, and what to answer with"}
		},"required":["task"]}}}`),
}

// hasOwnSlot reports whether the model server has a slot for subagents, so
// that running one leaves the main conversation's cache as it is.
func (agent *Agent) hasOwnSlot() bool {
	return agent.slotCount >= 2
}

// saveMainCache keeps the main conversation's cache aside while a subagent
// takes the server's only slot, and returns what puts it back, so that the
// main conversation is not read again from the start. It needs the server
// started with --slot-save-path; without it, or with a slot of its own for
// subagents, there is nothing to do.
func (agent *Agent) saveMainCache(ctx context.Context) (restore func()) {
	if agent.slotCount != 1 || agent.cannotSaveSlot {
		return func() {}
	}

	saveCtx, cancel := context.WithTimeout(ctx, slotSaveTimeout)
	defer cancel()

	fileName := slotFileName(agent.directory)

	if err := agent.client.SlotAction(saveCtx, agent.conversationSlot(), "save", fileName); err != nil {
		// Only the server's refusal turns saving off. Stop pressed during the
		// save, a save past its timeout or a lost connection say nothing
		// about whether the server can save, so it is asked.
		if ctx.Err() == nil {
			if canSave, isKnown := agent.client.CanSaveSlots(ctx); isKnown && !canSave {
				agent.cannotSaveSlot = true
			}
		}

		return func() {}
	}

	return func() {
		restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), slotSaveTimeout)
		defer cancel()

		agent.client.SlotAction(restoreCtx, agent.conversationSlot(), "restore", fileName)
	}
}

// slotFileName names the saved cache after the project, so two projects
// using one server do not restore each other's.
func slotFileName(directory string) string {
	digest := sha256.Sum256([]byte(directory))

	return "focus-" + hex.EncodeToString(digest[:8]) + ".bin"
}

// subagentSystemPrompt is the subagent's own prompt, followed by AGENTS.md.
func (agent *Agent) subagentSystemPrompt() string {
	systemPrompt := fillPrompt(agent.promptText("subagent"), agent.directory)

	if agent.projectInstructions != "" {
		systemPrompt += instructionsHeading + agent.projectInstructions
	}

	return systemPrompt
}

// subagentTools are the main turn's tools without subagent and switch: a
// subagent researches, so it does not start another, nor switch the user's
// conversation.
func (agent *Agent) subagentTools() []json.RawMessage {
	var schemas []json.RawMessage

	for _, schema := range agent.offeredTools() {
		if name := schemaToolName(schema); name != subagentToolName && name != switchToolName {
			schemas = append(schemas, schema)
		}
	}

	return schemas
}

// runSubagent does the task of one subagent call and returns its result,
// and whether the main turn goes on: not when the user stopped it or denied
// one of the subagent's calls, which ends a turn as it does in the main one.
func (agent *Agent) runSubagent(ctx context.Context, call ToolCall) (string, bool) {
	var arguments struct {
		Task string `json:"task"`
	}

	if err := decodeArguments(json.RawMessage(call.Arguments), &arguments); err != nil {
		return "Error: " + err.Error(), true
	}

	if strings.TrimSpace(arguments.Task) == "" {
		return "Error: the task is empty. Call subagent again with the whole task in task.", true
	}

	restoreMainCache := agent.saveMainCache(ctx)
	defer restoreMainCache()

	brief := Message{Role: "user", Content: arguments.Task}
	agent.record(Record{Message: brief, Parent: call.ID})

	run := agent.subagentRun(call, []Message{brief})
	result, err := agent.runRounds(ctx, run)

	if ctx.Err() != nil {
		return stoppedResult, false
	}

	// The subagent stopped because nothing more could be saved, not because
	// of the user: the main turn stops too.
	if agent.sessionError != nil {
		return agent.sessionStopError().Error(), false
	}

	if err != nil {
		return fmt.Sprintf("Error: the subagent's model call failed: %v", err), true
	}

	switch result.end {
	case runCallsStopped:
		return subagentStopped("the user denied one of its tool calls", result.lastText), false

	case runWrappedUp:
		return agent.finishSubagent(ctx, run, "its context is almost full", result.lastText)

	case runOutOfRounds:
		return agent.finishSubagent(ctx, run, fmt.Sprintf("it reached its limit of %d model calls", run.maxRounds()), result.lastText)
	}

	if result.lastText == "" {
		return "The subagent finished without an answer.", true
	}

	return result.lastText, true
}

// subagentRun is a subagent's run: a conversation of its own, kept in the
// session under its call, with subagentTools. When its context fills, old
// tool output is pruned as the chat's compaction does first; it is not
// summarised, as the whole conversation is the task at hand. Past
// subagentWrapUpAt even then, it must answer.
func (agent *Agent) subagentRun(call ToolCall, history []Message) *modelRun {
	systemPrompt := agent.subagentSystemPrompt()
	tools := agent.subagentTools()
	count := &tokenCount{}

	usedShare := func() float64 {
		if agent.contextSize == 0 || count.bytes == 0 {
			return 0
		}

		return float64(count.estimate(promptBytes(systemPrompt, history, tools))) / float64(agent.contextSize)
	}

	return &modelRun{
		slot:         subagentSlot,
		toggles:      agent.turnToggles,
		maxRounds:    func() int { return currentLimits().SubagentRounds },
		parent:       call.ID,
		systemPrompt: func() string { return systemPrompt },
		tools:        func() []json.RawMessage { return tools },
		history:      func() []Message { return history },
		count:        count,

		keep: func(record Record) {
			agent.record(record)
			history = append(history, record.historyMessage())
		},

		makeRoom: func(context.Context, int) (string, error) {
			if usedShare() > compactAt() {
				if prunedHistory, isPruned := prunedMessages(history); isPruned {
					history = prunedHistory
					agent.forgetSeenFiles(call.ID)
					agent.forgetLooks(call.ID)
				}
			}

			share := usedShare()

			if share > subagentWrapUpAt {
				return "", errWrapUp
			}

			// The highest mark passed, with every call from then on.
			note := ""

			for _, contextNote := range contextNotes {
				if share > contextNote.share {
					note = contextNote.text
				}
			}

			return note, nil
		},

		runCalls: func(ctx context.Context, calls []ToolCall) (bool, error) {
			resultsStart := len(agent.records)
			keepsGoing := agent.runTools(ctx, calls, call.ID)

			for _, record := range agent.records[resultsStart:] {
				if record.Parent == call.ID && record.Role == "tool" {
					history = append(history, record.Message)
				}
			}

			return keepsGoing && agent.sessionError == nil, nil
		},
	}
}

// finishSubagent asks a subagent that must stop before it is done for its
// answer, so the main agent still learns what it found. Its tools stay in
// the request, as dropping them would make the server read the whole
// conversation again when it is nearly full; a call it makes anyway is
// dropped. When even that fails, its last words are all there is.
func (agent *Agent) finishSubagent(ctx context.Context, run *modelRun, reason, lastText string) (string, bool) {
	run.dropsCalls = true

	reply, _, err := agent.modelCall(ctx, run, run.maxRounds(), subagentFinishNote)

	if ctx.Err() != nil {
		return stoppedResult, false
	}

	if err == nil && strings.TrimSpace(reply.Content) != "" {
		lastText = reply.Content
	}

	return subagentStopped(reason, lastText), true
}

func subagentStopped(reason, lastText string) string {
	if lastText == "" {
		return fmt.Sprintf("The subagent stopped because %s, before it had an answer.", reason)
	}

	return fmt.Sprintf("The subagent stopped because %s. Its last words:\n\n%s", reason, lastText)
}
