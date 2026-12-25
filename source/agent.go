package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	tools "github.com/patrickMelo/focus-tools/package"
)

const (
	contextFullAt = 0.9
	deniedResult  = "The user denied this action."
	stoppedResult = "[stopped by the user]"

	// Sent while the running turn alone fills this share of the context,
	// which compaction cannot free: it keeps the turn whole.
	turnContextNoteAt = 0.5
	turnContextNote   = "Note from Focus: this turn has used half of the context, and its own reads cannot be compacted away. Read only what you still need, and prefer focus__search or a subagent to reading whole files."

	// Sent once compaction has run and the context is still past the point
	// where it starts: the next calls may hit the limit that ends the turn.
	contextFullNote = "Note from Focus: the context is nearly full and cannot be freed during this turn. Do not call any tool: answer now with what you did and found, and say what is left to do, so the user can tell you to continue."

	// Sent with a turn's last allowed model call.
	lastRoundNote = "Note from Focus: this is the last model call this turn may make. Do not call any tool: answer now with what you did and found, and say what is left to do, so the user can tell you to continue."
	skippedResult = "Skipped: the turn ended before this call ran."

	disabledToolResult  = "Skipped: the user turned the %s tool off for this project. Do without it, or ask them to turn it on in Settings."
	untrustedToolResult = "Skipped: this folder is not trusted yet, so only the tools that look are available: focus__read, focus__list and focus__search. Tell the user what you would do; they can trust the folder with Review in the banner above the input."
	contextFullText     = "The context is over 90% full and compaction could not make enough room. Rewind to an earlier message, or use Archive to start a new session; this one is kept in .focus/archive."
)

var errBusy = errors.New("a turn is already running")

// Event is everything the agent reports to the outside. Type is one of:
// text, reasoning, progress, tool_writing, tool_call, approval_request,
// tool_result, usage, model, summary, compacting, compaction, context_parts,
// session_stats, archive and error; a replayed session also gives user,
// continue and handoff. The server adds user, continue, handoff, reset,
// compacting, done, project, folder, trust, prompts, profiles, tools,
// toggles, approval, limits, images, fetch, connection, appearance,
// model_status, mcp and skills.
// Only the active profile's agent reaches the pages.
type Event struct {
	Type        string `json:"type"`
	Enabled     bool   `json:"enabled,omitempty"` // folder, trust, prompts, archive, and an approval answer
	Text        string `json:"text,omitempty"`    // text, reasoning, summary, tool_result, model, project, error
	ID          string `json:"id,omitempty"`      // tool call id
	Tool        string `json:"tool,omitempty"`
	Args        string `json:"args,omitempty"`   // raw JSON, tool_call only
	Parent      string `json:"parent,omitempty"` // the subagent call a tool_call, approval_request or tool_result belongs to
	Usage       *Usage `json:"usage,omitempty"`
	ContextSize int    `json:"context_size,omitempty"`
	Rule        string `json:"rule,omitempty"` // approval_request: what Always Allow would add

	// Profile is the profile a handoff came from. Note is what an
	// approval_request tells the user beside the call, as what a switch
	// does to the other profile's session.
	Profile       string          `json:"profile,omitempty"`
	DisabledTools []string        `json:"disabled_tools,omitempty"` // tools only
	Note          string          `json:"note,omitempty"`
	Profiles      *ProfilesConfig `json:"profiles,omitempty"` // profiles only

	// CompactAt is the share of the context above which compaction starts,
	// on the events that carry the context's parts. KeepsTurn says a
	// compaction's summary covers only what came before the running turn,
	// which stays in the context whole.
	CompactAt float64 `json:"compact_at,omitempty"`
	KeepsTurn bool    `json:"keeps_turn,omitempty"`

	// When it happened, in Unix milliseconds: stamped by the hub, or for a
	// replayed session the time of its record.
	// Duration is how long a replayed reply reasoned, in milliseconds.
	Time     int64 `json:"time,omitempty"`
	Duration int64 `json:"duration,omitempty"`

	Parts      *ContextParts      `json:"parts,omitempty"`       // usage, compaction, context_parts
	Stats      *SessionStats      `json:"stats,omitempty"`       // session_stats only
	Images     []ImageRef         `json:"images,omitempty"`      // user and tool_result
	Display    *tools.Display     `json:"display,omitempty"`     // tool_result of a built-in command: what the page shows of it
	Call       *tools.Description `json:"call,omitempty"`        // tool_call of a built-in command: what the page shows of it
	Progress   *PromptProgress    `json:"progress,omitempty"`    // progress: with Parent for a subagent, Text "compaction" for a compaction
	Appearance *Appearance        `json:"appearance,omitempty"`  // appearance only
	MCP        []MCPServerStatus  `json:"mcp,omitempty"`         // mcp only
	MCPTrusted bool               `json:"mcp_trusted,omitempty"` // mcp only: the servers connect by themselves on this machine

	BuiltInTools []ToolInfo          `json:"built_in_tools,omitempty"` // tools only: every built-in tool, for the Tools page
	Fetch        *FetchConfig        `json:"fetch,omitempty"`          // fetch only
	ImagesConfig *ImagesConfig       `json:"images_config,omitempty"`  // images only
	Limits       *LimitsConfig       `json:"limits,omitempty"`         // limits only
	Connection   *ConnectionSettings `json:"connection,omitempty"`     // connection only
	Skills       []Skill             `json:"skills,omitempty"`         // skills only
	Toggles      *Toggles            `json:"toggles,omitempty"`        // toggles only
	Approval     *ApprovalConfig     `json:"approval,omitempty"`       // approval only
	ModelStatus  *ModelStatus        `json:"model_status,omitempty"`   // model_status only
}

type Agent struct {
	// The profile the agent runs, and the other one's agent, for what a
	// switch tells the user about its session.
	profile string
	other   *Agent

	// A switch the last turn made, for the app to carry out; see
	// profile.go. Set during the turn and taken after it, without the
	// mutex.
	pendingSwitch atomic.Pointer[switchRequest]

	// The session's messages and when the last record was written, read by
	// the other profile's agent without the mutex, which its turn holds.
	messageCount   atomic.Int32
	lastRecordTime atomic.Int64

	client        *Client
	directory     string
	defaultPrompt string // the built-in system prompt, for this directory
	basePrompt    string // the system prompt in use, without the project's instructions: the default or an override
	session       *Session
	emit          func(Event)

	// mutex is held for a whole turn; it guards everything below.
	mutex   sync.Mutex
	records []Record  // the whole session, as in the file
	history []Message // what the model is sent, built from the records
	summary string    // stands in for the records the history leaves out

	// The working-time clock: when the time not yet given to a record
	// began, zero outside a turn, and how much of it approvals waited.
	workStart time.Time
	waitedMs  int64

	stats SessionStats

	// Whether the user trusts this folder. Until then the model may only use
	// the tools that look, and AGENTS.md and the skills stay out of the
	// prompt: they come with the repository.
	isTrusted       bool
	promptIsTrusted bool // the trust the system prompt was last made for
	isPromptBuilt   bool

	systemPrompt        string // the base prompt followed by the project's instructions and skills
	projectInstructions string // the content of AGENTS.md, empty without one
	skillsSection       string // the list of skills in the system prompt, empty without any

	// The tools the model is offered, taken at the start of each turn and
	// compaction and kept until the next. An MCP server that starts late,
	// stops or changes its tools in the meantime changes nothing in the
	// middle of a turn, so the model server's cache of the prompt stays good.
	tools []json.RawMessage

	contextSize int
	slotCount   int        // the model server's slots; zero when it did not say
	count       tokenCount // the server's count of the prompt at the last call, and its size

	// The parts of the prompt that seldom change, counted by the model
	// server, with the text each count belongs to: see countPromptParts.
	countedParts map[string]countedText

	// The record whose count was taken from the session file, or -1 once a
	// model call or compaction has counted since. The prompt and tools are
	// only known for sure later, when the folder's trust is set, so the
	// count is measured against them again then.
	loadedCountRecord int

	// The first failure to write the session file. The positions that
	// compaction records hold count the records in memory, so once one
	// failed to be written the turn stops, and the next one starts from
	// the file again.
	sessionError error
	modelName    string
	turnToggles  Toggles  // the current turn's Thinking and effort, for a subagent it starts
	effortLevels []string // the reasoning levels the model's template takes

	canSee bool // the model takes images

	// The images of the conversation as the model server takes them, by
	// name. Every model call sends them all again, and a name is its
	// content's hash, so each is read and encoded once. Only the turn uses
	// it; a compaction or a new conversation empties it.
	imageURLs map[string]string

	// The server refused to save a slot, as one started without
	// --slot-save-path does; it is not asked again.
	cannotSaveSlot bool

	approvals chan approval

	// The rules for calls that run without asking; none in an untrusted
	// folder. Not guarded by mutex, so a rule saved during a turn applies
	// to its next call.
	allowRules atomic.Pointer[[]string]

	// The longest side focus__read gives an image, from the images setting.
	imageMaxSide atomic.Int32

	// The built-in tools the user turned off for this project. It is not
	// guarded by mutex, so that the page can change it during a turn; the
	// turn keeps the tools it started with, and refuses the others.
	disabledTools atomic.Pointer[[]string]

	// What the model did with its calls to tools outside the library in
	// this turn, by conversation: see checks.go. The files it has read are
	// in its conversation, below.
	callLogs map[string]*callLog

	// What each conversation was told and shown by the built-in commands,
	// for the tools library: see commands.go.
	conversations map[string]*tools.Conversation
}

// NewAgent continues the session described by records, which is empty for a
// new project.
func NewAgent(client *Client, directory, systemPrompt string, session *Session, records []Record, emit func(Event)) *Agent {
	agent := &Agent{
		client:        client,
		directory:     directory,
		defaultPrompt: systemPrompt,
		basePrompt:    systemPrompt,
		systemPrompt:  systemPrompt,
		session:       session,
		emit:          emit,
		approvals:     make(chan approval),
	}

	agent.loadRecords(records)

	return agent
}

// loadRecords makes the stored records the whole conversation.
func (agent *Agent) loadRecords(records []Record) {
	agent.records = records
	agent.messageCount.Store(0)
	agent.lastRecordTime.Store(0)
	agent.stats = SessionStats{}

	for _, record := range records {
		agent.countRecord(record)
	}

	agent.conversations = nil
	agent.imageURLs = nil
	agent.history, agent.summary = buildHistory(records)
	agent.count.tokens = 0
	agent.loadedCountRecord = -1

	// A subagent's counts belong to its own conversation.
	for position, record := range records {
		if record.Usage != nil && record.Parent == "" {
			agent.count.tokens = record.Usage.PromptTokens
			agent.loadedCountRecord = position
		}
	}

	agent.measureLoadedCount()
}

// measureLoadedCount sets the size the loaded count belongs to: the prompt
// a reply was the answer to, or the conversation a compaction left. The
// reply's reasoning is not part of it: it is never sent again.
func (agent *Agent) measureLoadedCount() {
	// Without a count there is nothing to scale; a count set by hand, as
	// tests do, belongs to the conversation as it is.
	if agent.loadedCountRecord < 0 {
		agent.count.bytes = promptBytes(agent.fullSystemPrompt(), agent.history, agent.offeredTools())
		return
	}

	countedEnd := agent.loadedCountRecord

	if agent.records[countedEnd].Role == "compaction" {
		countedEnd++
	}

	countedHistory, countedSummary := buildHistory(agent.records[:countedEnd])
	agent.count.bytes = promptBytes(withSummary(agent.systemPrompt, countedSummary), countedHistory, agent.offeredTools())
}

// Send runs one turn: the user's message, then model calls and tool runs
// until the model answers without calling a tool. The app, which owns the
// turn, sends the done event once Send has returned.
//
// It waits for the lock: whatever else holds it, such as the check for
// changed instructions, holds it only briefly.
func (agent *Agent) Send(ctx context.Context, text string, images []ImageRef, toggles Toggles) error {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	return agent.reportTurn(ctx, agent.runTurn(ctx, Record{Message: Message{Role: "user", Content: text, Images: images}}, toggles))
}

// Continue runs a turn again after it was cut off, as when the model server
// stopped mid-answer. Where the model's own reply was the last thing it
// said, a short message asks it to go on; after a tool's result it simply
// takes its next step.
func (agent *Agent) Continue(ctx context.Context, toggles Toggles) error {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	// Either way the turn leaves a record, so a replayed session shows the
	// same "Continued" note the page showed live.
	resumeRecord := Record{Message: Message{Role: "continue"}}

	// After a failed write the history in memory may end otherwise than the
	// file, which is what the turn goes on from.
	if err := agent.reloadAfterFailedWrite(); err != nil {
		return agent.reportTurn(ctx, err)
	}

	if needsContinuePrompt(agent.history) {
		resumeRecord = Record{Message: Message{Role: "user", Content: continuePrompt}, Resumed: true}
	}

	return agent.reportTurn(ctx, agent.runTurn(ctx, resumeRecord, toggles))
}

const continuePrompt = "Your last reply was cut off. Continue from where it stopped."

// needsContinuePrompt reports whether the history ends in a reply of the
// model's: sent again as it is, the model server would either refuse a last
// assistant message or take it as the start of the next one.
func needsContinuePrompt(history []Message) bool {
	return len(history) > 0 && history[len(history)-1].Role == "assistant"
}

// reportTurn shows and records the error that ended a turn, and passes it
// on.
func (agent *Agent) reportTurn(ctx context.Context, err error) error {
	// Stopping is the user's own action, not something to report as an error.
	if err != nil && ctx.Err() == nil {
		agent.emit(Event{Type: "error", Text: err.Error()})
		agent.record(Record{Message: Message{Role: "error", Content: err.Error()}})
	}

	return err
}

// approval is the user's answer to the approval request for one tool call.
type approval struct {
	callID    string
	isAllowed bool
}

// Approve answers the approval request for the tool call with this id. It
// does nothing when no request is waiting, and the waiting request ignores
// an answer meant for another call: a button left over from an earlier
// request, or in another tab, cannot approve the next one.
func (agent *Agent) Approve(callID string, isAllowed bool) {
	select {
	case agent.approvals <- approval{callID: callID, isAllowed: isAllowed}:
	default:
	}
}

// LoadServerInfo learns the model name and context size, and reports the
// name when it changed. Failing is not fatal: the model server may not be
// running yet, so a turn tries again, and until then what was known stays.
// It must not run at the same time as a turn.
func (agent *Agent) LoadServerInfo(ctx context.Context) {
	info, err := agent.client.ServerInfo(ctx)

	if err != nil {
		return
	}

	// Another model, context or slot count means the server was restarted,
	// perhaps with --slot-save-path this time.
	isNewModel := info.ModelName != agent.modelName

	if isNewModel || info.ContextSize != agent.contextSize || info.SlotCount != agent.slotCount {
		agent.cannotSaveSlot = false
	}

	agent.contextSize = info.ContextSize
	agent.slotCount = info.SlotCount
	agent.modelName = info.ModelName
	agent.effortLevels = info.EffortLevels
	agent.canSee = info.CanSee

	if isNewModel {
		agent.emit(Event{Type: "model", Text: info.ModelName})
	}
}

// imageLoader reads a message's images for the model server, or is nil for
// a model that cannot see them.
func (agent *Agent) imageLoader() func(ImageRef) (string, error) {
	if !agent.canSee {
		return nil
	}

	if agent.imageURLs == nil {
		agent.imageURLs = map[string]string{}
	}

	return func(ref ImageRef) (string, error) {
		if dataURL, isKnown := agent.imageURLs[ref.Name]; isKnown {
			return dataURL, nil
		}

		dataURL, err := imageDataURL(agent.directory, ref)

		if err == nil {
			agent.imageURLs[ref.Name] = dataURL
		}

		return dataURL, err
	}
}

// ForgetServerInfo makes the next turn ask the model server for its model,
// context and slots again, after the address changed. It takes the lock, so
// the caller must not hold Agent.mutex.
func (agent *Agent) ForgetServerInfo() {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	agent.contextSize = 0
	agent.slotCount = 0
	agent.cannotSaveSlot = false
}

// Reset archives the session and starts an empty one. The model and the
// allow rules stay as they are.
//
// Reset, WipeArchive and Rewind are called by the app between turns, so
// the lock is held at most briefly by something else, and they wait for it.
func (agent *Agent) Reset() error {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	if err := agent.session.Reset(); err != nil {
		return err
	}

	// The new file is empty, as the records now are: they are alike again.
	agent.sessionError = nil
	agent.loadRecords(nil)

	return nil
}

// turnNote is what the model is told before a call near a limit that
// would end the turn without an answer, the most pressing first, or nothing.
func (agent *Agent) turnNote(round int) string {
	if round == currentLimits().MaxRounds-1 {
		return lastRoundNote
	}

	if agent.contextSize == 0 {
		return ""
	}

	contextSize := float64(agent.contextSize)

	// compactIfNeeded has just run, so a share still past its threshold is
	// one compaction could not bring down.
	if float64(agent.estimatedTokens()) > compactAt()*contextSize {
		return contextFullNote
	}

	var turnMessages []Message

	for _, record := range agent.records[currentTurnStart(agent.records):] {
		if record.belongsInHistory() {
			turnMessages = append(turnMessages, record.Message)
		}
	}

	if float64(agent.count.estimate(promptBytes("", turnMessages, nil))) > turnContextNoteAt*contextSize {
		return turnContextNote
	}

	return ""
}

// usableToggles makes sure a template that takes a reasoning level always
// gets one the server lists: the saved level when it is one of them, else
// the first, as the page shows. A template that takes none gets none.
func (agent *Agent) usableToggles(toggles Toggles) Toggles {
	if len(agent.effortLevels) == 0 {
		toggles.ReasoningEffort = ""
	} else if !slices.Contains(agent.effortLevels, toggles.ReasoningEffort) {
		toggles.ReasoningEffort = agent.effortLevels[0]
	}

	return toggles
}

// CompactAndArchive has the model summarise the whole conversation, archives
// the session as Reset does, and starts the new one from that summary alone.
// It returns the new session's records for the pages. Like Compact, it is a
// turn owned by the app; nothing is archived when there is nothing to
// summarise or the summary fails.
func (agent *Agent) CompactAndArchive(ctx context.Context) ([]Record, error) {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	if err := agent.compactWhole(ctx); err != nil {
		return nil, err
	}

	// The summary must be in the file before the file is archived, or the
	// new session would start without it.
	if agent.sessionError != nil {
		err := agent.sessionStopError()
		agent.emit(Event{Type: "error", Text: err.Error()})

		return nil, err
	}

	compaction := agent.records[len(agent.records)-1]

	if err := agent.session.Reset(); err != nil {
		agent.emit(Event{Type: "error", Text: "The session could not be archived: " + err.Error()})
		return nil, err
	}

	agent.loadRecords(nil)
	agent.record(Record{Message: Message{Role: "compaction", Content: compaction.Content}, Usage: compaction.Usage, ContextSize: compaction.ContextSize})
	agent.loadRecords(agent.records)

	return agent.records, nil
}

// WipeArchive deletes this profile's archived sessions, and returns how
// many it deleted.
func (agent *Agent) WipeArchive() (int, error) {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	return agent.session.WipeArchive()
}

// Rewind takes the conversation back to just before one of the user's
// messages, counted from zero, and returns the records that are left. Files
// the model changed since then stay as they are.
func (agent *Agent) Rewind(userMessageNumber int) ([]Record, error) {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	records, err := agent.session.Rewind(userMessageNumber)

	if err != nil {
		return nil, err
	}

	agent.loadRecords(records)

	return records, nil
}

// SettingEvents describes what a page shows besides the conversation, for a
// page that has just been cleared by a reset or a rewind.
func (agent *Agent) SettingEvents() []Event {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	var events []Event

	if agent.modelName != "" {
		events = append(events, Event{Type: "model", Text: agent.modelName})
	}

	if contextEvent := agent.contextEvent(); contextEvent != nil {
		events = append(events, *contextEvent)
	}

	events = append(events, agent.statsEvent())

	// Archive, Compact and Archive, and Rewind send these events again, so
	// the page learns of a new archived session with them.
	if agent.session != nil {
		events = append(events, Event{Type: "archive", Enabled: agent.session.HasArchive()})
	}

	return events
}

// SetAllowRules sets the rules for calls that run without asking; the app
// keeps them in the config and passes none while the folder is untrusted.
func (agent *Agent) SetAllowRules(rules []string) {
	agent.allowRules.Store(&rules)
}

// record adds to the conversation: to the history the model sees, when the
// record belongs there, and always to the session file.
func (agent *Agent) record(record Record) {
	now := time.Now()

	if record.Time == 0 {
		record.Time = now.UnixMilli()
	}

	record.WorkMs = agent.takeWorkMs(now)
	agent.records = append(agent.records, record)
	agent.countRecord(record)

	agent.emit(agent.statsEvent())

	if record.Role == "compaction" {
		agent.history, agent.summary = buildHistory(agent.records)
		agent.imageURLs = nil
	} else if record.belongsInHistory() {
		agent.history = append(agent.history, record.historyMessage())
	}

	// After a failed write the file no longer matches the records, and a
	// compaction's positions count records: nothing more is written until
	// the session is read again from the file.
	if agent.sessionError != nil {
		return
	}

	if err := agent.session.Append(record); err != nil {
		agent.sessionError = err
		agent.emit(Event{Type: "error", Text: "The session could not be saved: " + err.Error()})
	}
}

// SetSession gives an agent started in a folder without .focus the session
// made when the user chose to use Focus there.
func (agent *Agent) SetSession(session *Session, records []Record) {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	agent.session = session
	agent.loadRecords(records)
}

// reloadAfterFailedWrite starts again from the session file after a write
// failed, so that a turn or a compaction works on the conversation the
// file holds.
func (agent *Agent) reloadAfterFailedWrite() error {
	if agent.sessionError == nil {
		return nil
	}

	session, records, err := OpenNamedSession(agent.directory, profileOf(agent.profile).session)

	if err != nil {
		return fmt.Errorf("the session file could not be read again after a failed write: %w", err)
	}

	agent.session.Close()
	agent.session = session
	agent.sessionError = nil
	agent.loadRecords(records)

	return nil
}

func (agent *Agent) sessionStopError() error {
	return fmt.Errorf("the session file could not be written (%v), so the turn stopped: the conversation and the file must stay alike. Free some space; the next message continues from what the file holds.", agent.sessionError)
}

// thinkingMs is how long the model reasoned, in milliseconds: until it
// started on anything else, or until the reply ended.
func thinkingMs(start, end time.Time) int64 {
	if start.IsZero() {
		return 0
	}

	if end.IsZero() {
		end = time.Now()
	}

	return end.Sub(start).Milliseconds()
}

// runTurn records the turn's first record, unless it is empty, and then
// calls the model and runs tools until the model answers without a call.
func (agent *Agent) runTurn(ctx context.Context, firstRecord Record, toggles Toggles) error {
	if err := agent.reloadAfterFailedWrite(); err != nil {
		return err
	}

	defer agent.startWork()()

	agent.prepareRun(ctx)
	agent.callLogs = nil
	agent.startConversations()
	agent.pendingSwitch.Store(nil)
	toggles = agent.usableToggles(toggles)
	agent.turnToggles = toggles

	agent.record(firstRecord)

	result, err := agent.runRounds(ctx, agent.turnRun(toggles))

	if err == nil && result.end == runOutOfRounds {
		err = fmt.Errorf("the turn was ended after %d model calls without a final answer.", currentLimits().MaxRounds)
	}

	return err
}

// turnRun is the chat's run: the session's conversation, compacted when
// the context fills, with every tool the turn started with.
func (agent *Agent) turnRun(toggles Toggles) *modelRun {
	return &modelRun{
		slot:         agent.conversationSlot(),
		toggles:      toggles,
		maxRounds:    func() int { return currentLimits().MaxRounds },
		systemPrompt: agent.fullSystemPrompt,
		tools:        agent.offeredTools,
		history:      func() []Message { return agent.history },
		keep:         agent.record,
		count:        &agent.count,
		makeRoom:     agent.makeTurnRoom,

		onReply: func(usage Usage) {
			agent.loadedCountRecord = -1
			agent.emit(Event{Type: "usage", Usage: &usage, ContextSize: agent.contextSize, Parts: agent.contextParts(), CompactAt: compactAt()})
		},

		runCalls: func(ctx context.Context, calls []ToolCall) (bool, error) {
			keepsGoing := agent.runTools(ctx, calls, "")

			if agent.sessionError != nil {
				return false, agent.sessionStopError()
			}

			if !keepsGoing {
				return false, ctx.Err()
			}

			return true, nil
		},
	}
}

// makeTurnRoom compacts when the context is nearly full, and ends the turn
// when even that left too little room. Near a limit that would end the
// turn, the model is asked to finish first: the tools stay offered, as
// dropping them would make the server read the whole prompt again.
func (agent *Agent) makeTurnRoom(ctx context.Context, round int) (string, error) {
	if err := agent.compactIfNeeded(ctx); err != nil {
		return "", err
	}

	if agent.contextSize > 0 && float64(agent.estimatedTokens()) > contextFullAt*float64(agent.contextSize) {
		return "", errors.New(contextFullText)
	}

	return agent.turnNote(round), nil
}

// Records returns a copy of the session's records, for a page to show.
func (agent *Agent) Records() []Record {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	return slices.Clone(agent.records)
}

// countRecord keeps the numbers a switch shows of this session.
func (agent *Agent) countRecord(record Record) {
	if record.Parent == "" && (record.Role == "user" || record.Role == "assistant") {
		agent.messageCount.Add(1)
	}

	if record.Time > agent.lastRecordTime.Load() {
		agent.lastRecordTime.Store(record.Time)
	}

	agent.stats.add(record)
}

// startWork starts the working-time clock for a turn or a compaction, and
// returns what stops it. A compaction inside a turn leaves the turn's clock.
func (agent *Agent) startWork() (stop func()) {
	if !agent.workStart.IsZero() {
		return func() {}
	}

	agent.workStart = time.Now()
	agent.waitedMs = 0

	return func() { agent.workStart = time.Time{} }
}

// takeWorkMs is the working time since the last record, which the next
// record carries.
func (agent *Agent) takeWorkMs(now time.Time) int64 {
	if agent.workStart.IsZero() {
		return 0
	}

	workMs := max(now.Sub(agent.workStart).Milliseconds()-agent.waitedMs, 0)
	agent.workStart = now
	agent.waitedMs = 0

	return workMs
}

// runTools runs the calls in order and reports whether the turn should
// continue. Every call gets a result in the history, even when the turn ends
// early, because the model's reply is only valid with one result per call.
// parent is the subagent call these calls were made in, or empty.
func (agent *Agent) runTools(ctx context.Context, calls []ToolCall, parent string) bool {
	for position, call := range calls {
		// Nothing more reaches the file after a failed write, so a call that
		// changed something would be lost to the next turn, which goes on
		// from the file: none runs.
		if agent.sessionError != nil {
			agent.skipCalls(calls[position:], parent)
			return false
		}

		agent.emit(Event{Type: "tool_call", ID: call.ID, Tool: call.Name, Args: call.Arguments, Parent: parent, Call: callView(call)})

		if agent.isToolDisabled(call.Name) {
			agent.addResult(call, fmt.Sprintf(disabledToolResult, call.Name), parent)
			continue
		}

		// A name the model made up fails at once, rather than asking the
		// user to approve a call that cannot run, and holding up the calls
		// after it while they decide.
		if !isKnownTool(call.Name) {
			agent.addResult(call, agent.unknownToolResult(call.Name, parent), parent)
			continue
		}

		if !agent.isToolAllowed(call.Name) {
			agent.addResult(call, untrustedToolResult, parent)
			continue
		}

		if call.Name == subagentToolName && parent != "" {
			agent.addResult(call, nestedSubagentResult, parent)
			continue
		}

		checkedCall, prepared, refusal := agent.checkCall(call, parent)

		if refusal != "" {
			agent.addResult(call, refusal, parent)
			continue
		}

		call = checkedCall

		if refusal := pathRefusal(agent.directory, agent.isTrusted, call); refusal != "" {
			agent.addResult(call, refusal, parent)
			continue
		}

		if call.Name == subagentToolName {
			result, keepsGoing := agent.runSubagent(ctx, call)
			agent.addResult(call, result, parent)

			if keepsGoing {
				continue
			}
		} else if call.Name == switchToolName {
			agent.addResult(call, agent.runSwitch(ctx, call, parent), parent)

			// A switch that went ahead ends the turn; a refused one lets the
			// model go on.
			if agent.pendingSwitch.Load() == nil && ctx.Err() == nil {
				continue
			}
		} else if endResult := agent.waitForApproval(ctx, call, parent); endResult != "" {
			agent.addResult(call, endResult, parent)
		} else {
			// An image is read here, as only the agent knows whether the model
			// can see; text goes to the library.
			if result, images, isImage := agent.readImageFile(call); isImage {
				agent.addResult(call, result, parent, images...)
			} else if prepared != nil {
				agent.addOutput(call, runBuiltinCommand(ctx, agent.directory, *prepared, agent.commandCaller(parent)), parent)
			} else {
				agent.addResult(call, runTool(ctx, agent.directory, call), parent)
			}

			if ctx.Err() == nil {
				continue
			}
		}

		agent.skipCalls(calls[position+1:], parent)

		return false
	}

	return true
}

// skipCalls gives each call that will not run its result, as the model's
// reply is only valid with one result per call.
func (agent *Agent) skipCalls(calls []ToolCall, parent string) {
	for _, skippedCall := range calls {
		agent.emit(Event{Type: "tool_call", ID: skippedCall.ID, Tool: skippedCall.Name, Args: skippedCall.Arguments, Parent: parent, Call: callView(skippedCall)})
		agent.addResult(skippedCall, skippedResult, parent)
	}
}

// waitForApproval asks the user about a call, unless it needs no approval
// or an allow rule lets it run. It returns an empty string when the call
// may run, or the result to record in its place when the user denied it or
// stopped the turn.
func (agent *Agent) waitForApproval(ctx context.Context, call ToolCall, parent string) string {
	// The owner's instructions change only with the user's yes, also
	// through a tool that otherwise runs without asking, such as one of an
	// MCP server set not to ask.
	if changesInstructions(agent.directory, call) {
		return agent.ask(ctx, call, parent, "")
	}

	if !needsApproval(agent.directory, call) {
		return ""
	}

	if rules := agent.allowRules.Load(); rules != nil && isAllowedByRules(*rules, agent.directory, call) {
		return ""
	}

	return agent.ask(ctx, call, parent, "")
}

// ask asks the user about a call and waits for the answer, whatever the
// allow rules say.
func (agent *Agent) ask(ctx context.Context, call ToolCall, parent, note string) string {
	// The rule Always Allow would add; rules wait for the folder's trust. A
	// switch has none, as no rule covers it.
	var rule string

	if agent.isTrusted && call.Name != switchToolName {
		rule = suggestedRule(agent.directory, call)
	}

	agent.emit(Event{Type: "approval_request", ID: call.ID, Parent: parent, Rule: rule, Note: note})

	// The user's time to answer is not the working time.
	waitStart := time.Now()
	defer func() { agent.waitedMs += time.Since(waitStart).Milliseconds() }()

	for {
		select {
		case answer := <-agent.approvals:
			if answer.callID != call.ID {
				continue
			}

			agent.emit(Event{Type: "approval_answered", ID: call.ID, Parent: parent, Enabled: answer.isAllowed})

			if !answer.isAllowed {
				return deniedResult
			}

			return ""

		case <-ctx.Done():
			return stoppedResult
		}
	}
}

func (agent *Agent) addResult(call ToolCall, result, parent string, images ...ImageRef) {
	agent.addResultWith(call, result, parent, nil, images)
}

// maxDisplayBytes is the most a record keeps of what the page shows of a
// result, which holds all of it, not only the page the model saw: a long
// file read would otherwise fill the session.
const maxDisplayBytes = 256 << 10

// addOutput adds the result of a built-in command, with what the page
// shows of it, which is saved so that a reloaded page shows the same.
func (agent *Agent) addOutput(call ToolCall, output tools.Output, parent string) {
	display := output.Display().Cut(maxDisplayBytes)
	agent.addResultWith(call, output.Text, parent, &display, nil)
}

func (agent *Agent) addResultWith(call ToolCall, result, parent string, display *tools.Display, images []ImageRef) {
	agent.noteCall(call, result, parent)
	agent.emit(Event{Type: "tool_result", ID: call.ID, Text: result, Parent: parent, Images: images, Display: display})
	agent.record(Record{Message: Message{Role: "tool", ToolCallID: call.ID, Content: result, Images: images}, Parent: parent, Display: display})
}
