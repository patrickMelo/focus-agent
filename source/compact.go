package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

//go:embed prompts/compact.md
var summaryInstruction string

const (
	// About 8,000 tokens of the newest tool output are never pruned: the
	// model is probably still working with them.
	recentToolOutputBytes = 28 * 1024

	// Results this short are not worth pruning. They are mostly the
	// confirmations of edits, which are the record of what was changed.
	smallResultBytes = 200

	maxSummaryTokens = 1500
	prunedResult     = "[output removed to save context; run it again if needed]"
	summaryHeading   = "\n\n## Summary of the earlier conversation\n\n"
)

// isPrunable reports whether the message is a tool result large enough to
// be worth taking out of the model's context.
func isPrunable(message Message) bool {
	return message.Role == "tool" && len(message.Content) > smallResultBytes
}

// prunedMessages is compaction's first step for a conversation kept as
// messages, as a subagent's is: tool output older than the newest
// recentToolOutputBytes of it is replaced by a short note. It reports
// whether anything was left to prune.
func prunedMessages(history []Message) ([]Message, bool) {
	pruned := slices.Clone(history)
	recentBytes := 0
	isPruned := false

	for position := len(pruned) - 1; position >= 0; position-- {
		if pruned[position].Role != "tool" {
			continue
		}

		if recentBytes > recentToolOutputBytes && isPrunable(pruned[position]) {
			pruned[position].Content = prunedResult
			isPruned = true
			continue
		}

		recentBytes += len(pruned[position].Content)
	}

	return pruned, isPruned
}

// buildHistory turns the session's records into what the model is sent: the
// messages, and the summary that stands in for the ones left out. Compaction
// records decide the difference between the two. A record at a position
// before the latest keep_from is left out; a tool result at a position
// before the latest prune_before is replaced by a short note.
func buildHistory(records []Record) (history []Message, summary string) {
	pruneBefore, keepFrom := 0, 0

	for _, record := range records {
		if record.Role != "compaction" {
			continue
		}

		pruneBefore = max(pruneBefore, record.PruneBefore)

		if record.Content != "" {
			keepFrom = record.KeepFrom
			summary = record.Content
		}
	}

	for position := keepFrom; position < len(records); position++ {
		record := records[position]

		if !record.belongsInHistory() {
			continue
		}

		message := record.historyMessage()

		if position < pruneBefore && isPrunable(record.Message) {
			message.Content = prunedResult
		}

		history = append(history, message)
	}

	return history, summary
}

// pruneBoundary returns the position before which tool results are pruned:
// everything older than the newest recentToolOutputBytes of tool output.
func pruneBoundary(records []Record) int {
	recentBytes := 0

	for position := len(records) - 1; position >= 0; position-- {
		if records[position].Role != "tool" || records[position].Parent != "" {
			continue
		}

		recentBytes += len(records[position].Content)

		if recentBytes > recentToolOutputBytes {
			return position + 1
		}
	}

	return 0
}

// currentTurnStart returns the position of the user's latest message. What
// comes before it can be summarised; the turn itself must stay whole, or the
// model would lose the task it is working on.
func currentTurnStart(records []Record) int {
	for position := len(records) - 1; position >= 0; position-- {
		// A Continue starts a turn of its own, as the page shows it.
		if (records[position].Role == "user" || records[position].Role == "continue") && records[position].Parent == "" {
			return position
		}
	}

	return 0
}

// promptBytes is the size of everything a model call is sent. Tokens are
// only counted by the model server, after a call; in between, the count is
// estimated from how much this size has changed.
func promptBytes(systemPrompt string, history []Message, tools []json.RawMessage) int {
	total := len(systemPrompt)

	for _, schema := range tools {
		total += len(schema)
	}

	thinkingFrom := thinkingSentFrom(history)

	for position, message := range history {
		total += len(message.Content) + imageBytes(message.Images)

		if position >= thinkingFrom {
			total += len(message.Thinking)
		}

		for _, call := range message.ToolCalls {
			total += len(call.Name) + len(call.Arguments)
		}
	}

	return total
}

// withRecord returns the records followed by one more, leaving the given
// slice as it is.
func withRecord(records []Record, record Record) []Record {
	return append(slices.Clip(records), record)
}

// withSummary returns the system prompt followed by the summary, when there
// is one.
func withSummary(systemPrompt, summary string) string {
	if summary == "" {
		return systemPrompt
	}

	return systemPrompt + summaryHeading + summary
}

func (agent *Agent) fullSystemPrompt() string {
	return withSummary(agent.systemPrompt, agent.summary)
}

// estimatedTokens is the token count of the next model call, estimated from
// the last count the model server gave.
func (agent *Agent) estimatedTokens() int {
	return agent.count.estimate(promptBytes(agent.fullSystemPrompt(), agent.history, agent.offeredTools()))
}

// ContextParts says what fills the context, in tokens. The model server only
// counts the whole, so the parts are estimated from their share of the
// prompt's size. A summary counts as conversation: it is what is left of it.
type ContextParts struct {
	SystemPrompt int `json:"system_prompt"` // the project's instructions included, the skills list not
	Tools        int `json:"tools"`
	Skills       int `json:"skills"` // the list in the system prompt and the loaded skills still in the history
	Images       int `json:"images"` // estimated from their size in pixels
	Conversation int `json:"conversation"`

	// The parts above that the model server counted, rather than estimated
	// from their size: system_prompt, tools or skills.
	Counted []string `json:"counted,omitempty"`
}

// loadedSkillBytes counts the results of focus__skill still in the
// history, pruned ones as they are now.
func loadedSkillBytes(history []Message) int {
	isSkillCall := map[string]bool{}
	resultBytes := 0

	for _, message := range history {
		for _, call := range message.ToolCalls {
			if call.Name == "focus__skill" {
				isSkillCall[call.ID] = true
			}
		}

		if message.Role == "tool" && isSkillCall[message.ToolCallID] {
			resultBytes += len(message.Content)
		}
	}

	return resultBytes
}

func (agent *Agent) contextParts() *ContextParts {
	totalBytes := promptBytes(agent.fullSystemPrompt(), agent.history, agent.offeredTools())
	totalTokens := agent.count.estimate(totalBytes)

	if totalTokens == 0 || totalBytes == 0 {
		return nil
	}

	tokensPerByte := float64(totalTokens) / float64(totalBytes)
	estimate := func(byteCount int) int { return int(float64(byteCount) * tokensPerByte) }

	texts := agent.promptPartTexts()
	parts := &ContextParts{}

	// Each part is the server's count when it has one for the text as it
	// is now, and an estimate from its size otherwise.
	for _, part := range []struct {
		name   string
		tokens *int
	}{{"system_prompt", &parts.SystemPrompt}, {"tools", &parts.Tools}, {"skills", &parts.Skills}} {
		if counted, isCounted := agent.countedParts[part.name]; isCounted && counted.text == texts[part.name] {
			*part.tokens = counted.tokens
			parts.Counted = append(parts.Counted, part.name)
		} else {
			*part.tokens = estimate(len(texts[part.name]))
		}
	}

	// Skills loaded in the conversation change with every turn, so they are
	// estimated.
	parts.Skills += estimate(loadedSkillBytes(agent.history))

	// A model that cannot see gets a line for each image, which counts as
	// conversation.
	if agent.canSee {
		for _, message := range agent.history {
			for _, ref := range message.Images {
				parts.Images += imageTokens(ref)
			}
		}
	}

	parts.Conversation = max(totalTokens-parts.SystemPrompt-parts.Tools-parts.Skills-parts.Images, 0)

	return parts
}

// countedText is a part of the prompt and the model server's count of it.
type countedText struct {
	text   string
	tokens int
}

// promptPartTexts returns the parts of the prompt the context breakdown
// shows apart, as text: the system prompt without its skills list, the
// tools as the server receives them, and the skills list.
func (agent *Agent) promptPartTexts() map[string]string {
	toolsJSON, _ := json.Marshal(agent.offeredTools())
	skillsSection := agent.promptSkillsSection()

	return map[string]string{
		"system_prompt": strings.TrimSuffix(agent.systemPrompt, skillsSection),
		"tools":         string(toolsJSON),
		"skills":        skillsSection,
	}
}

// countPromptParts has the model server count the parts of the prompt that
// changed since they were last counted. They seldom change, so this is
// mostly a few cheap requests at the first turn. A server that cannot
// count leaves the parts to be estimated.
func (agent *Agent) countPromptParts(ctx context.Context) {
	countCtx, cancel := context.WithTimeout(ctx, tokenizeTimeout)
	defer cancel()

	if agent.countedParts == nil {
		agent.countedParts = map[string]countedText{}
	}

	for name, text := range agent.promptPartTexts() {
		if counted, isCounted := agent.countedParts[name]; isCounted && counted.text == text {
			continue
		}

		if text == "" {
			agent.countedParts[name] = countedText{}
			continue
		}

		tokens, err := agent.client.Tokenize(countCtx, text)

		if err != nil {
			return
		}

		agent.countedParts[name] = countedText{text: text, tokens: tokens}
	}
}

// contextEvent tells a page what fills the context right now. It is nil
// while no model call has been counted yet.
func (agent *Agent) contextEvent() *Event {
	parts := agent.contextParts()

	if parts == nil {
		return nil
	}

	return &Event{Type: "context_parts", Parts: parts, ContextSize: agent.contextSize, CompactAt: compactAt()}
}

// compactIfNeeded makes room when the context is nearly full. Old tool
// output is pruned first; if that does not free enough, the model writes a
// summary that replaces everything before the current turn.
func (agent *Agent) compactIfNeeded(ctx context.Context) error {
	if agent.contextSize == 0 || float64(agent.estimatedTokens()) <= compactAt()*float64(agent.contextSize) {
		return nil
	}

	// The page says why the turn waits before the model answers.
	agent.emit(Event{Type: "compacting"})

	hasChanged, err := agent.compact(ctx, false)

	// Only once old results were pruned away may the model look again;
	// forgetting every round would keep the repeated-look check from firing.
	if hasChanged && err == nil {
		agent.forgetLooks("")
	}

	return err
}

// Compact is the user asking for a compaction now, between turns: old tool
// output is pruned and the model summarises the whole conversation so far.
// Like a turn, it is owned by the app, which sends the done event after it.
func (agent *Agent) Compact(ctx context.Context) error {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	return agent.compactWhole(ctx)
}

// compactWhole summarises the whole conversation, for Compact and for
// Compact and Archive. A change always comes with a summary, which Compact
// and Archive starts the new session from: compact fails rather than
// return an empty one. An error is shown, but not kept: it is about the
// request, not the conversation.
func (agent *Agent) compactWhole(ctx context.Context) error {
	if err := agent.reloadAfterFailedWrite(); err != nil {
		return err
	}

	defer agent.startWork()()

	agent.prepareRun(ctx)

	hasChanged, err := agent.compact(ctx, true)

	if err == nil && !hasChanged {
		err = errors.New("There is nothing to compact yet.")
	}

	if err != nil && ctx.Err() == nil {
		agent.emit(Event{Type: "error", Text: err.Error()})
	}

	return err
}

// compact prunes old tool output and, when that is not enough or the whole
// conversation is to be summarised, has the model write a summary. During a
// turn the summary covers what came before the turn, which itself must stay
// whole. It reports whether anything changed. The session file keeps the
// whole conversation either way and gains one compaction record.
func (agent *Agent) compact(ctx context.Context, wholeConversation bool) (bool, error) {
	compaction := Record{Message: Message{Role: "compaction"}, PruneBefore: pruneBoundary(agent.records)}
	prunedHistory, _ := buildHistory(withRecord(agent.records, compaction))
	prunedTokens := agent.count.estimate(promptBytes(agent.fullSystemPrompt(), prunedHistory, agent.offeredTools()))
	summariseBefore := currentTurnStart(agent.records)

	if wholeConversation {
		summariseBefore = len(agent.records)
	}

	// A summary already reaching the turn leaves nothing new before it: a
	// second one would only summarise the same records again.
	isSummarised := latestKeepFrom(agent.records) >= summariseBefore

	if !isSummarised && (wholeConversation || float64(prunedTokens) > summariseAt()*float64(agent.contextSize)) {
		earlierHistory := agent.historyToSummarise(agent.records[:summariseBefore], compaction)

		// With nothing there, there is nothing to summarise.
		if len(earlierHistory) > 0 {
			summary, summaryUsage, err := agent.summarise(ctx, earlierHistory)

			if err != nil {
				return false, err
			}

			compaction.KeepFrom = summariseBefore
			compaction.Content = summary
			compaction.SummaryUsage = summaryUsage
		}
	}

	compactedHistory, compactedSummary := buildHistory(withRecord(agent.records, compaction))
	compactedBytes := promptBytes(withSummary(agent.systemPrompt, compactedSummary), compactedHistory, agent.offeredTools())
	compactedTokens := agent.count.estimate(compactedBytes)

	// The summary the user asked for is kept even when it is longer than
	// what it replaces: Compact and Archive starts the new session from it.
	isAskedSummary := wholeConversation && compaction.Content != ""

	// Nothing was gained: everything prunable was already pruned. Sizes
	// are compared, as a small gain can round to no token at all.
	if !isAskedSummary && compactedBytes >= promptBytes(agent.fullSystemPrompt(), agent.history, agent.offeredTools()) {
		return false, nil
	}

	compaction.Usage = &Usage{PromptTokens: compactedTokens}
	compaction.ContextSize = agent.contextSize

	keepsTurn := compaction.Content != "" && compaction.KeepFrom < len(agent.records)

	agent.record(compaction)
	agent.conversations[""].Forget()
	agent.count.tokens = compactedTokens
	// The recorded compaction gives the history and summary just measured.
	agent.count.bytes = compactedBytes
	agent.loadedCountRecord = -1
	agent.emit(Event{Type: "compaction", Usage: compaction.Usage, ContextSize: agent.contextSize, Parts: agent.contextParts(), KeepsTurn: keepsTurn, CompactAt: compactAt()})

	return true, nil
}

// latestKeepFrom is the position the latest summary keeps the records
// from, as buildHistory finds it, or 0 without a summary.
func latestKeepFrom(records []Record) int {
	keepFrom := 0

	for _, record := range records {
		if record.Role == "compaction" && record.Content != "" {
			keepFrom = record.KeepFrom
		}
	}

	return keepFrom
}

// historyToSummarise returns what the model is shown to write the summary
// from. The model server still holds the conversation as the last request
// sent it, tool output and all; sending it the same way lets the server
// reuse what it has read, where the pruned history would differ from the
// first pruned tool result on and be read again. The pruned history is sent
// only when the whole one, with room for the summary, would not fit.
func (agent *Agent) historyToSummarise(records []Record, compaction Record) []Message {
	if agent.contextSize != 0 {
		wholeHistory, _ := buildHistory(records)
		wholeTokens := agent.count.estimate(promptBytes(agent.fullSystemPrompt(), wholeHistory, agent.offeredTools()))

		if float64(wholeTokens+maxSummaryTokens) <= contextFullAt*float64(agent.contextSize) {
			return wholeHistory
		}
	}

	prunedHistory, _ := buildHistory(withRecord(records, compaction))

	return prunedHistory
}

// summarise asks the model for a summary of the given history, streaming it
// to the page as it is written.
func (agent *Agent) summarise(ctx context.Context, history []Message) (string, *Usage, error) {
	messages := []Message{{Role: "system", Content: agent.fullSystemPrompt()}}
	messages = append(messages, history...)
	messages = append(messages, Message{Role: "user", Content: agent.promptText("compaction")})

	// The tools are sent although the summary must not use them: the model
	// server writes them into the start of the prompt, and without them it
	// would have to read again even the part that pruning left unchanged.
	// A model that calls one anyway is asked once more without them.
	var totalUsage Usage

	for _, offeredTools := range [][]json.RawMessage{agent.offeredTools(), nil} {
		request := agent.newRequest(messages, offeredTools, Toggles{}, agent.conversationSlot())
		request.MaxTokens = maxSummaryTokens

		reply, usage, err := agent.client.Chat(ctx, request, agent.deltaHandler("", true))

		if err != nil {
			return "", nil, err
		}

		totalUsage = addUsage(totalUsage, usage)

		if reply.Content != "" {
			return reply.Content, &totalUsage, nil
		}
	}

	return "", nil, errors.New("The model returned an empty summary. Try again, or compact later.")
}

// addUsage sums two model calls, keeping the speed of the whole: a summary
// asked twice is one cost.
func addUsage(first, second Usage) Usage {
	total := Usage{
		PromptTokens:     first.PromptTokens + second.PromptTokens,
		CachedTokens:     first.CachedTokens + second.CachedTokens,
		CompletionTokens: first.CompletionTokens + second.CompletionTokens,
	}

	var seconds float64

	for _, usage := range []Usage{first, second} {
		if usage.TokensPerSecond > 0 {
			seconds += float64(usage.CompletionTokens) / usage.TokensPerSecond
		}
	}

	if seconds > 0 {
		total.TokensPerSecond = float64(total.CompletionTokens) / seconds
	}

	return total
}
