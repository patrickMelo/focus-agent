package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// OpenSession loads Build's session, as most tests need.
func OpenSession(projectDirectory string) (*Session, []Record, error) {
	return OpenNamedSession(projectDirectory, buildSessionName)
}

func sessionPath(directory string) string {
	return filepath.Join(directory, focusDirectoryName, buildSessionName+".jsonl")
}

// onlyArchive returns what the one archived copy of a session holds.
func onlyArchive(test *testing.T, directory string) string {
	test.Helper()
	archivePath := filepath.Join(directory, focusDirectoryName, archiveDirectory)
	archives, err := os.ReadDir(archivePath)

	if err != nil || len(archives) != 1 {
		test.Fatalf("archives %v, error %v", archives, err)
	}

	archived, err := os.ReadFile(filepath.Join(archivePath, archives[0].Name()))

	if err != nil {
		test.Fatal(err)
	}

	return string(archived)
}

func TestSessionRoundTrip(test *testing.T) {
	directory := test.TempDir()
	session, records, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	if len(records) != 0 {
		test.Fatalf("a new session has %d records", len(records))
	}

	written := []Record{
		{Message: Message{Role: "user", Content: "change beta"}},
		{
			Message:     Message{Role: "assistant", Content: "On it.", ToolCalls: []ToolCall{{ID: "call1", Name: "focus__edit", Arguments: `{"path":"notes.txt"}`}}},
			Reasoning:   "The user wants an edit.",
			Usage:       &Usage{PromptTokens: 100, CachedTokens: 80, CompletionTokens: 20, TokensPerSecond: 19.5},
			ContextSize: 65536,
		},
		{Message: Message{Role: "tool", ToolCallID: "call1", Content: "Edited notes.txt."}},
		{Message: Message{Role: "error", Content: "server error"}},
	}

	for _, record := range written {
		if err := session.Append(record); err != nil {
			test.Fatal(err)
		}
	}

	_, loaded, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	if !reflect.DeepEqual(loaded, written) {
		test.Errorf("loaded %+v\nwant   %+v", loaded, written)
	}
}

func TestSessionRepairsAfterCrash(test *testing.T) {
	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	calls := []ToolCall{{ID: "call1", Name: "focus__read", Arguments: "{}"}, {ID: "call2", Name: "focus__shell", Arguments: "{}"}}
	session.Append(Record{Message: Message{Role: "user", Content: "go"}})
	session.Append(Record{Message: Message{Role: "assistant", ToolCalls: calls}})
	session.Append(Record{Message: Message{Role: "tool", ToolCallID: "call1", Content: "file content"}})

	// The crash happened while the second tool ran and a record was being written.
	file, err := os.OpenFile(sessionPath(directory), os.O_APPEND|os.O_WRONLY, 0o644)

	if err != nil {
		test.Fatal(err)
	}

	file.WriteString(`{"role":"tool","tool_call_id":"call2","cont`)
	file.Close()

	_, records, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	if len(records) != 4 {
		test.Fatalf("got %d records, want 4", len(records))
	}

	repair := records[3]

	if repair.Role != "tool" || repair.ToolCallID != "call2" || repair.Content != interruptedResult {
		test.Errorf("repair record %+v", repair)
	}

	// The repair is stored, so loading again changes nothing.
	_, reloaded, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	if !reflect.DeepEqual(reloaded, records) {
		test.Errorf("second load differs: %+v", reloaded)
	}
}

func TestSessionReset(test *testing.T) {
	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	// Resetting an empty session archives nothing.
	if err := session.Reset(); err != nil {
		test.Fatal(err)
	}

	archivePath := filepath.Join(directory, focusDirectoryName, archiveDirectory)

	if _, err := os.Stat(archivePath); !os.IsNotExist(err) {
		test.Errorf("an empty session was archived: %v", err)
	}

	session.Append(Record{Message: Message{Role: "user", Content: "before"}})

	if err := session.Reset(); err != nil {
		test.Fatal(err)
	}

	session.Append(Record{Message: Message{Role: "user", Content: "after"}})

	_, records, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	if len(records) != 1 || records[0].Content != "after" {
		test.Errorf("records after reset: %+v", records)
	}

	if archived := onlyArchive(test, directory); !strings.Contains(archived, `"content":"before"`) {
		test.Errorf("archived content %q", archived)
	}
}

func TestSessionRejectsCorruptLine(test *testing.T) {
	directory := test.TempDir()

	if err := os.MkdirAll(filepath.Join(directory, focusDirectoryName), 0o755); err != nil {
		test.Fatal(err)
	}

	content := `{"role":"user","content":"one"}` + "\nnot json\n"

	if err := os.WriteFile(sessionPath(directory), []byte(content), 0o644); err != nil {
		test.Fatal(err)
	}

	_, _, err := OpenSession(directory)

	if err == nil || !strings.Contains(err.Error(), "line 2") {
		test.Errorf("error %v, want one that names line 2", err)
	}
}

func TestHistoryAndEventsFromRecords(test *testing.T) {
	records := []Record{
		{Message: Message{Role: "user", Content: "hello"}},
		{Message: Message{Role: "assistant"}, Reasoning: "stopped while thinking"},
		{Message: Message{Role: "error", Content: "server error"}},
		{Message: Message{Role: "user", Content: "again"}},
		{Message: Message{Role: "assistant", Content: "hi"}, Reasoning: "greet", Usage: &Usage{PromptTokens: 10, CompletionTokens: 2}},
	}

	agent := NewAgent(&Client{}, "", "", nil, records, func(Event) {})
	var historyRoles []string

	for _, message := range agent.history {
		historyRoles = append(historyRoles, message.Role)
	}

	if got := strings.Join(historyRoles, " "); got != "user user assistant" {
		test.Errorf("history roles %q", got)
	}

	// The prompt's count alone: the reply is measured by its size.
	if agent.count.tokens != 10 {
		test.Errorf("used tokens %d, want 10", agent.count.tokens)
	}

	var eventTypes []string

	for _, event := range eventsFromRecords(records) {
		eventTypes = append(eventTypes, event.Type)
	}

	if got := strings.Join(eventTypes, " "); got != "user reasoning error user reasoning text usage done" {
		test.Errorf("event types %q", got)
	}
}

func TestSessionRewind(test *testing.T) {
	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	session.Append(Record{Message: Message{Role: "user", Content: "first question"}})
	session.Append(Record{Message: Message{Role: "assistant", Content: "first answer"}})
	session.Append(Record{Message: Message{Role: "user", Content: "second question"}})
	session.Append(Record{Message: Message{Role: "assistant", Content: "second answer"}})

	if _, err := session.Rewind(2); err != errNoSuchMessage {
		test.Errorf("rewinding to a message that does not exist: %v", err)
	}

	keptRecords, err := session.Rewind(1)

	if err != nil {
		test.Fatal(err)
	}

	if len(keptRecords) != 2 || keptRecords[1].Content != "first answer" {
		test.Errorf("records kept by the rewind: %+v", keptRecords)
	}

	// What is written next must follow the records that were kept.
	session.Append(Record{Message: Message{Role: "user", Content: "another question"}})

	_, records, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	if len(records) != 3 || records[1].Content != "first answer" || records[2].Content != "another question" {
		test.Errorf("records after the rewind: %+v", records)
	}

	if archived := onlyArchive(test, directory); !strings.Contains(archived, `"content":"second answer"`) {
		test.Errorf("the archive does not hold the whole session: %q", archived)
	}

	// Rewinding to the first message leaves an empty session.
	keptRecords, err = session.Rewind(0)

	if err != nil || len(keptRecords) != 0 {
		test.Errorf("rewinding to the first message kept %+v, error %v", keptRecords, err)
	}
}

func TestSaveAppearance(test *testing.T) {
	projectDirectory := test.TempDir()
	configPath := configPathIn(projectDirectory)

	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		test.Fatal(err)
	}

	if err := os.WriteFile(configPath, []byte(`{"listen": "127.0.0.1:7900", "unknown": [1, 2]}`), 0o644); err != nil {
		test.Fatal(err)
	}

	if err := saveConfigKey(projectDirectory, "appearance", Appearance{Mode: "dark", Accent: "teal"}); err != nil {
		test.Fatal(err)
	}

	config, err := loadConfig(projectDirectory)

	if err != nil || config.Listen != "127.0.0.1:7900" || config.Appearance != (Appearance{Mode: "dark", Accent: "teal"}) {
		test.Errorf("config %+v, error %v", config, err)
	}

	// A key Focus does not know is still there.
	if data, _ := os.ReadFile(configPath); !strings.Contains(string(data), `"unknown"`) {
		test.Errorf("config file lost a key: %s", data)
	}

	// What is not a known mode or accent falls back to the default.
	if err := os.WriteFile(configPath, []byte(`{"appearance": {"mode": "neon"}}`), 0o644); err != nil {
		test.Fatal(err)
	}

	if config, _ := loadConfig(projectDirectory); config.Appearance != (Appearance{Mode: "system", Accent: "indigo"}) {
		test.Errorf("appearance %+v", config.Appearance)
	}
}

func TestSessionWipe(test *testing.T) {
	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	archivePath := filepath.Join(directory, focusDirectoryName, archiveDirectory)
	if err := os.MkdirAll(filepath.Join(archivePath, "skill-notes-20261210-120000"), 0o755); err != nil {
		test.Fatal(err)
	}

	writeTestFile(test, archivePath, "session-20261210-120000.000.jsonl", "{}\n")

	session.Append(Record{Message: Message{Role: "user", Content: "before"}})

	if !session.HasArchive() {
		test.Error("an archived session is not seen")
	}

	deletedSessions, err := session.WipeArchive()

	if err != nil {
		test.Fatal(err)
	}

	// A skill's archived folder is no session to wipe.
	if session.HasArchive() {
		test.Error("the archive still counts as holding sessions")
	}

	archivedSessions, _ := filepath.Glob(filepath.Join(archivePath, "session-*.jsonl"))

	if deletedSessions != 1 {
		test.Errorf("deleted %d sessions", deletedSessions)
	}

	if len(archivedSessions) != 0 {
		test.Errorf("archived sessions left: %v", archivedSessions)
	}

	if _, err := os.Stat(filepath.Join(archivePath, "skill-notes-20261210-120000")); err != nil {
		test.Errorf("the archived skill is gone: %v", err)
	}

	// The current session keeps its message.
	session.Append(Record{Message: Message{Role: "user", Content: "after"}})

	_, records, err := OpenSession(directory)

	if err != nil || len(records) != 2 || records[0].Content != "before" {
		test.Errorf("records after wiping: %+v, %v", records, err)
	}
}

func TestMergeStreamedText(test *testing.T) {
	events := []Event{
		{Type: "user", Text: "hi"},
		{Type: "reasoning", Text: "Let "}, {Type: "reasoning", Text: "me think."},
		{Type: "text", Text: "Hel"}, {Type: "text", Text: "lo"},
		{Type: "tool_call", ID: "call1"},
		{Type: "text", Text: "Done."},
	}

	merged := mergeStreamedText(events)
	var shown []string

	for _, event := range merged {
		shown = append(shown, event.Type+":"+event.Text)
	}

	want := "user:hi reasoning:Let me think. text:Hello tool_call: text:Done."

	if strings.Join(shown, " ") != want {
		test.Errorf("merged into %q", strings.Join(shown, " "))
	}

	// The stored events are left as they were.
	if events[3].Text != "Hel" {
		test.Errorf("the stored event changed to %q", events[3].Text)
	}
}

func TestNestedCrashRepair(test *testing.T) {
	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	for _, record := range []Record{
		{Message: Message{Role: "user", Content: "question"}},
		{Message: Message{Role: "assistant", ToolCalls: []ToolCall{{ID: "call1", Name: "focus__subagent", Arguments: `{"task":"t"}`}}}},
		{Message: Message{Role: "user", Content: "t"}, Parent: "call1"},
		{Message: Message{Role: "assistant", ToolCalls: []ToolCall{{ID: "call1.0.0", Name: "focus__shell", Arguments: `{"command":"sleep 99"}`}}}, Parent: "call1"},
	} {
		if err := session.Append(record); err != nil {
			test.Fatal(err)
		}
	}

	session.Close()

	_, records, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	nestedRepaired, mainRepaired := false, false

	for _, record := range records {
		if record.Role == "tool" && record.Content == interruptedResult {
			nestedRepaired = nestedRepaired || (record.ToolCallID == "call1.0.0" && record.Parent == "call1")
			mainRepaired = mainRepaired || (record.ToolCallID == "call1" && record.Parent == "")
		}
	}

	if !nestedRepaired || !mainRepaired {
		test.Errorf("repairs: nested %v, main %v", nestedRepaired, mainRepaired)
	}
}

// The page numbers only the messages the user wrote, so a Continue's message
// to the model, and its marker, must not shift Rewind onto another message.
func TestRewindSkipsContinue(test *testing.T) {
	session, _, err := OpenSession(test.TempDir())

	if err != nil {
		test.Fatal(err)
	}

	session.Append(Record{Message: Message{Role: "user", Content: "first question"}})
	session.Append(Record{Message: Message{Role: "assistant", Content: "cut off"}})
	session.Append(Record{Message: Message{Role: "user", Content: continuePrompt}, Resumed: true})
	session.Append(Record{Message: Message{Role: "assistant", Content: "the rest"}})
	session.Append(Record{Message: Message{Role: "continue"}})
	session.Append(Record{Message: Message{Role: "user", Content: "second question"}})

	keptRecords, err := session.Rewind(1)

	if err != nil {
		test.Fatal(err)
	}

	if len(keptRecords) != 5 || keptRecords[3].Content != "the rest" {
		test.Errorf("records kept by the rewind: %+v", keptRecords)
	}
}

// The working time counts the turn but not an approval's wait, and the
// session keeps it: a reload sums the records again.
func TestWorkTime(test *testing.T) {
	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	var agent *Agent

	agent = newProfileAgent(buildProfile, nil, directory, session, nil, func(event Event) {
		if event.Type == "approval_request" {
			go func() {
				time.Sleep(300 * time.Millisecond)
				agent.Approve(event.ID, true)
			}()
		}
	})

	stopWork := agent.startWork()
	time.Sleep(20 * time.Millisecond)
	agent.ask(test.Context(), ToolCall{ID: "call_1", Name: "focus__shell"}, "", "")
	agent.record(Record{Message: Message{Role: "assistant", Content: "done"}})
	stopWork()

	workMs := agent.records[0].WorkMs

	if workMs < 20 || workMs >= 300 {
		test.Errorf("working time %d ms, want the 20 ms of work without the 300 ms wait", workMs)
	}

	agent.record(Record{Message: Message{Role: "user", Content: "later"}})

	if agent.records[1].WorkMs != 0 {
		test.Errorf("time between turns counted: %d ms", agent.records[1].WorkMs)
	}

	session.Close()
	_, records, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	agent.loadRecords(records)

	if agent.stats.WorkMs != workMs {
		test.Errorf("reloaded working time %d ms, want %d", agent.stats.WorkMs, workMs)
	}
}

// The stats count turns, calls, tokens and compactions from the records,
// subagents' and summaries' included.
func TestSessionStats(test *testing.T) {
	var stats SessionStats

	records := []Record{
		{Message: Message{Role: "user", Content: "fix it"}},
		{Message: Message{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_1", Name: subagentToolName}}}, Usage: &Usage{PromptTokens: 1000, CachedTokens: 400, CompletionTokens: 100, TokensPerSecond: 50}},
		{Message: Message{Role: "assistant", Content: "found"}, Usage: &Usage{PromptTokens: 300, CompletionTokens: 300, TokensPerSecond: 100}, Parent: "call_1"},
		{Message: Message{Role: "tool", ToolCallID: "call_1", Content: "found"}},
		{Message: Message{Role: "tool", ToolCallID: "call_2", Content: deniedResult}},
		{Message: Message{Role: "tool", ToolCallID: "call_3", Content: deniedSwitchResult}},
		{Message: Message{Role: "compaction", Content: "summary"}, SummaryUsage: &Usage{PromptTokens: 500, CachedTokens: 500, CompletionTokens: 50}},
		{Message: Message{Role: "compaction"}},
		{Message: Message{Role: "user", Content: "brief"}, Handoff: researchProfile},
		{Message: Message{Role: "continue"}},
	}

	for _, record := range records {
		stats.add(record)
	}

	// Compact and Archive's new session starts from a copy of the summary,
	// which the archived session counted.
	var carriedStats SessionStats
	carriedStats.add(Record{Message: Message{Role: "compaction", Content: "summary"}, Usage: &Usage{PromptTokens: 100}})

	if carriedStats != (SessionStats{}) {
		test.Errorf("a carried summary is counted: %+v", carriedStats)
	}

	want := SessionStats{Turns: 3, ModelCalls: 3, SubagentCalls: 1, ToolCalls: 3, DeniedCalls: 2, SubagentTasks: 1, Compactions: 2, Summaries: 1, ProcessedTokens: 900, CachedTokens: 900, GeneratedTokens: 450, GeneratingMs: 5000}

	if stats != want {
		test.Errorf("stats %+v, want %+v", stats, want)
	}
}

// Once a write fails, nothing more is written: the disk may have room
// again by the next record, and a record that lands after a lost one puts
// the file out of step with the compactions' positions. The next turn reads
// the file again.
func TestNoWritesAfterAFailedOne(test *testing.T) {
	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	agent := NewAgent(&Client{}, directory, "prompt", session, nil, func(Event) {})
	agent.record(Record{Message: Message{Role: "user", Content: "kept"}})

	sessionFile := session.file
	fullDisk, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)

	if err != nil {
		test.Skip("no /dev/full:", err)
	}

	defer fullDisk.Close()

	session.file = fullDisk
	agent.record(Record{Message: Message{Role: "user", Content: "lost"}})
	session.file = sessionFile
	agent.record(Record{Message: Message{Role: "user", Content: "after the loss"}})

	if err := agent.reloadAfterFailedWrite(); err != nil {
		test.Fatal(err)
	}

	if len(agent.records) != 1 || agent.records[0].Content != "kept" {
		test.Errorf("records after reload: %+v", agent.records)
	}
}

// After a failed write no tool call runs: what it changed would never reach
// the file the next turn goes on from.
func TestNoToolRunsAfterAFailedWrite(test *testing.T) {
	agent := NewAgent(&Client{}, test.TempDir(), "prompt", nil, nil, func(Event) {})
	agent.sessionError = errors.New("disk full")

	calls := []ToolCall{{ID: "call_1", Name: "focus__list", Arguments: `{}`}}

	if agent.runTools(test.Context(), calls, "") {
		test.Error("the turn goes on after a failed write")
	}

	if last := agent.records[len(agent.records)-1]; last.Content != skippedResult {
		test.Errorf("result %q, want the skipped result", last.Content)
	}

	if _, err := agent.turnRun(Toggles{}).runCalls(test.Context(), calls); err == nil {
		test.Error("the turn's calls end without the session error")
	}
}
