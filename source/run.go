package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// A modelRun is one conversation with the model that goes round until the
// model answers without a tool call: the chat's turn or a subagent's task.
// Each round is the same: make room, call the model, keep the reply, run its
// calls. The runs differ only in what they keep, what they offer and how
// they make room, which their settings below say.
type modelRun struct {
	slot    int // mainSlot, researchSlot or subagentSlot, used when the server has them
	toggles Toggles

	// Read each round, so a change to the limits setting applies to a
	// running turn from its next round.
	maxRounds func() int

	// The subagent call the run's records and events belong to, or empty.
	// A subagent's replies' tool calls are renumbered under it, as the page
	// finds cards by id and a run's ids could repeat the main
	// conversation's.
	parent string

	// What each call sends: read every round, as compaction changes the
	// chat's summary and history, and the user may turn a tool off.
	systemPrompt func() string
	tools        func() []json.RawMessage
	history      func() []Message

	// keep adds a reply to the run's conversation and the session.
	keep func(Record)

	// count is the server's last count of the run's prompt, from which the
	// size of the next one is estimated.
	count *tokenCount

	// makeRoom runs before each call: it compacts or prunes when the
	// context fills, and returns a note for the model near a limit, which
	// goes with this call only. errWrapUp ends the rounds for an answer.
	makeRoom func(ctx context.Context, round int) (note string, err error)

	// runCalls runs a reply's tool calls and reports whether the rounds go
	// on; an error ends them with it.
	runCalls func(ctx context.Context, calls []ToolCall) (bool, error)

	onReply func(Usage) // optional: after a reply was kept and counted

	// dropsCalls keeps a reply's text but not its tool calls: set for a
	// last call that asks for an answer, whose calls would never run.
	dropsCalls bool
}

// How a run's rounds ended, when not with an error.
type runEnd int

const (
	runAnswered     runEnd = iota // the model answered without a tool call
	runCallsStopped               // runCalls said to stop, as when the user denied a call
	runWrappedUp                  // makeRoom said there is no room for another round
	runOutOfRounds                // every allowed round was used
)

type runResult struct {
	end runEnd

	// The text of the latest reply that had any, which is all a run that
	// stopped early has to show for itself.
	lastText string
}

// errWrapUp is makeRoom saying there is no room for another round with
// tools: the run's owner asks for an answer instead.
var errWrapUp = errors.New("no room for another round")

// tokenCount is the model server's count of a prompt, with the prompt's
// size. Tokens are only counted after a call; in between, a prompt's count
// is estimated from how much its size has changed.
type tokenCount struct {
	tokens int
	bytes  int
}

// estimate returns the tokens of a prompt of the given size.
func (count tokenCount) estimate(byteCount int) int {
	if count.bytes == 0 {
		return count.tokens
	}

	return int(float64(count.tokens) * float64(byteCount) / float64(count.bytes))
}

// runRounds goes round until the model answers, a setting of the run ends
// it, or a call fails.
func (agent *Agent) runRounds(ctx context.Context, run *modelRun) (runResult, error) {
	var result runResult
	var slips []string
	pendingNote := ""

	for round := 0; round < run.maxRounds(); round++ {
		note := pendingNote
		pendingNote = ""

		roomNote, err := run.makeRoom(ctx, round)

		if errors.Is(err, errWrapUp) {
			result.end = runWrappedUp
			return result, nil
		}

		if err != nil {
			return result, err
		}

		note = joinNotes(note, roomNote)

		reply, finishReason, err := agent.modelCall(ctx, run, round, note)

		if strings.TrimSpace(reply.Content) != "" {
			result.lastText = reply.Content
		}

		if err != nil {
			return result, err
		}

		if len(reply.ToolCalls) == 0 {
			// A small model's reply often looks like an answer but is not
			// one; it gets one more round, once per kind of slip.
			if slip := replySlip(reply, finishReason); slip != "" && !slices.Contains(slips, slip) {
				slips = append(slips, slip)
				pendingNote = slipNotes[slip]
				continue
			}

			result.end = runAnswered
			return result, nil
		}

		keepsGoing, err := run.runCalls(ctx, reply.ToolCalls)

		if err != nil {
			return result, err
		}

		if !keepsGoing {
			result.end = runCallsStopped
			return result, nil
		}
	}

	result.end = runOutOfRounds

	return result, nil
}

// modelCall makes one call of the run, with the note after the history
// when there is one, and keeps the reply. It returns the reply and why it
// ended. A call that fails keeps what the user already saw of it, but not
// tool calls that may be half received.
func (agent *Agent) modelCall(ctx context.Context, run *modelRun, round int, note string) (Message, string, error) {
	systemPrompt, history, tools := run.systemPrompt(), run.history(), run.tools()
	messages := append([]Message{{Role: "system", Content: systemPrompt}}, history...)

	if note != "" {
		messages = append(messages, Message{Role: "user", Content: note})
	}

	request := agent.newRequest(messages, tools, run.toggles, run.slot)
	// The note is counted, as the server's count of this prompt holds it.
	requestBytes := promptBytes(systemPrompt, history, tools) + len(note)

	var reasoning strings.Builder

	// The reasoning lasts from its first piece to the first piece of
	// anything else.
	var reasoningStart, reasoningEnd time.Time

	handleDelta := agent.deltaHandler(run.parent, false)

	reply, usage, err := agent.client.Chat(ctx, request, func(delta Delta) {
		if delta.Reasoning {
			reasoning.WriteString(delta.Text)

			if reasoningStart.IsZero() {
				reasoningStart = time.Now()
			}
		} else if delta.Progress == nil && !reasoningStart.IsZero() && reasoningEnd.IsZero() {
			reasoningEnd = time.Now()
		}

		handleDelta(delta)
	})

	thinkingTime := thinkingMs(reasoningStart, reasoningEnd)

	if err != nil {
		partialReply := Message{Role: "assistant", Content: reply.Content}

		if reply.Content != "" || reasoning.Len() > 0 {
			run.keep(Record{Message: partialReply, Reasoning: reasoning.String(), ThinkingMs: thinkingTime, Parent: run.parent})
		}

		return partialReply, "", err
	}

	if run.dropsCalls {
		reply.ToolCalls = nil
	}

	if run.parent != "" {
		for position := range reply.ToolCalls {
			reply.ToolCalls[position].ID = fmt.Sprintf("%s.%d.%d", run.parent, round, position)
		}
	}

	run.keep(Record{Message: withValidArguments(reply), Reasoning: reasoning.String(), ThinkingMs: thinkingTime, Usage: &usage, ContextSize: agent.contextSize, Parent: run.parent})

	// The count is the prompt's alone: the reply, and the reasoning sent
	// back with it within the turn, are added to the estimate by their
	// size, as everything after them will be.
	*run.count = tokenCount{tokens: usage.PromptTokens, bytes: requestBytes}

	if run.onReply != nil {
		run.onReply(usage)
	}

	return reply, usage.FinishReason, nil
}

// newRequest is every model call's request: the turn's sampling settings,
// the images, and the slot, so the main conversation and a subagent each
// keep their own cache.
func (agent *Agent) newRequest(messages []Message, tools []json.RawMessage, toggles Toggles, slot int) Request {
	request := Request{
		Messages:        messages,
		Tools:           tools,
		Thinking:        toggles.Thinking,
		ReasoningEffort: toggles.ReasoningEffort,
		Temperature:     temperature(),
		MaxTokens:       currentLimits().ReplyTokens,
		LoadImage:       agent.imageLoader(),
	}

	if agent.hasOwnSlot() {
		request.IsSlotPinned = true
		request.Slot = slot
	}

	return request
}

// prepareRun brings what every run reads up to date before it starts: the
// server's context size, AGENTS.md and the skills, the tools offered, and
// the server's counts of those parts, which must be taken of them as they
// now are. The server is asked every time, as a restart with another
// context size would otherwise go unnoticed until Focus restarts.
func (agent *Agent) prepareRun(ctx context.Context) {
	agent.LoadServerInfo(ctx)
	agent.loadProjectInstructions()
	agent.tools = agent.availableTools()
	agent.countPromptParts(ctx)
}

// The slips a reply without tool calls can show, and what the model is
// told after one. Each note goes with the next call only.
const (
	slipCutOff        = "cut_off"
	slipCallAsText    = "call_as_text"
	slipEmpty         = "empty"
	slipAnnouncedOnly = "announced"
)

var slipNotes = map[string]string{
	slipCutOff:        "Note from Focus: your last reply was cut off at the reply limit. Think less: answer now, or call the tool you need.",
	slipCallAsText:    "Note from Focus: your last reply wrote a tool call as text, so it did not run. Make it as a real tool call, with the tool's name and JSON arguments.",
	slipEmpty:         "Note from Focus: your last reply was empty. Answer the user, or call a tool.",
	slipAnnouncedOnly: "Note from Focus: your last reply said what you would do next, but made no tool call. Call the tool now, or give your final answer if the task is done.",
}

// toolCallMarkers are how chat templates write a tool call. In a reply's
// text they mean the server could not read the call.
var toolCallMarkers = []string{"<tool_call>", "<function=", "<|tool_call", "[TOOL_CALLS]", "<tool_calls>", `"name": "focus__`, `"name":"focus__`}

// replySlip names what is wrong with a reply that has no tool calls, or
// returns empty for a real answer.
func replySlip(reply Message, finishReason string) string {
	text := strings.TrimSpace(reply.Content)

	// An answer may quote a call in fenced code, as when it shows a session
	// log; a reply that is nothing but fenced code is a slipped call.
	markedText := withoutFencedCode(text)

	if strings.TrimSpace(markedText) == "" {
		markedText = text
	}

	switch {
	case finishReason == "length":
		return slipCutOff
	case slices.ContainsFunc(toolCallMarkers, func(marker string) bool { return strings.Contains(markedText, marker) }):
		return slipCallAsText
	case text == "":
		return slipEmpty
	case strings.HasSuffix(text, ":"):
		return slipAnnouncedOnly
	}

	return ""
}

// withoutFencedCode is the text with its ``` blocks left out; an unclosed
// one runs to the end.
func withoutFencedCode(text string) string {
	var outside strings.Builder

	for position, part := range strings.Split(text, "```") {
		if position%2 == 0 {
			outside.WriteString(part)
		}
	}

	return outside.String()
}

// joinNotes puts two notes for one call together.
func joinNotes(first, second string) string {
	if first == "" || second == "" {
		return first + second
	}

	return first + "\n\n" + second
}

// withValidArguments is the reply as the history keeps it: a call whose
// arguments are not JSON keeps {} instead, as a model server may refuse a
// conversation that holds such a call. The call itself runs with what the
// model wrote, so its error says what was wrong.
func withValidArguments(reply Message) Message {
	reply.ToolCalls = slices.Clone(reply.ToolCalls)

	for position, call := range reply.ToolCalls {
		if !json.Valid([]byte(call.Arguments)) {
			reply.ToolCalls[position].Arguments = "{}"
		}
	}

	return reply
}

// deltaHandler tells the page about one model call as its reply streams
// in: how far the server has read the prompt, then the reply. A turn's
// reply shows as it comes. A subagent's, with its call as parent, reaches
// the page only as the tool's result, so the page hears only when what it
// does changes: thinking, writing, or generating a call. A compaction's
// reply is the summary.
func (agent *Agent) deltaHandler(parent string, isSummary bool) func(Delta) {
	var lastActivity string

	return func(delta Delta) {
		if delta.Progress != nil {
			event := Event{Type: "progress", Progress: delta.Progress, Parent: parent}

			if isSummary {
				event.Text = "compaction"
			}

			agent.emit(event)
			return
		}

		eventType := "text"

		if delta.ToolName != "" {
			eventType = "tool_writing"
		} else if delta.Reasoning {
			eventType = "reasoning"
		}

		switch {
		case isSummary:
			if eventType == "text" {
				agent.emit(Event{Type: "summary", Text: delta.Text})
			}

		case parent == "":
			agent.emit(Event{Type: eventType, Text: delta.Text, Tool: delta.ToolName})

		case eventType+delta.ToolName != lastActivity:
			lastActivity = eventType + delta.ToolName
			agent.emit(Event{Type: eventType, Tool: delta.ToolName, Parent: parent})
		}
	}
}
