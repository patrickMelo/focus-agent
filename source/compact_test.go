package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func toolResult(callID string, size int) Record {
	return Record{Message: Message{Role: "tool", ToolCallID: callID, Content: strings.Repeat("x", size)}}
}

func textRecord(role, content string) Record {
	return Record{Message: Message{Role: role, Content: content}}
}

func TestPruneBoundary(test *testing.T) {
	records := []Record{
		textRecord("user", "question"),
		toolResult("first", 10_000),
		toolResult("second", 10_000),
		toolResult("third", 10_000),
		toolResult("fourth", 10_000),
	}

	// The two newest results fit in what is kept; the third does not.
	if boundary := pruneBoundary(records); boundary != 3 {
		test.Errorf("boundary %d, want 3", boundary)
	}

	if boundary := pruneBoundary(records[:3]); boundary != 0 {
		test.Errorf("boundary %d for little output, want 0", boundary)
	}
}

func TestBuildHistory(test *testing.T) {
	records := []Record{
		textRecord("user", "first question"),
		toolResult("large", 1_000),
		toolResult("small", 50),
		textRecord("assistant", "first answer"),
		textRecord("user", "second question"),
		toolResult("recent", 1_000),
	}

	testCases := []struct {
		name        string
		compaction  Record
		wantHistory string
		wantSummary string
	}{
		{
			name:        "pruned",
			compaction:  Record{Message: Message{Role: "compaction"}, PruneBefore: 5},
			wantHistory: "user:first question tool:pruned tool:kept assistant:first answer user:second question tool:kept",
		},
		{
			name:        "summarised",
			compaction:  Record{Message: Message{Role: "compaction", Content: "the summary"}, PruneBefore: 5, KeepFrom: 4},
			wantHistory: "user:second question tool:kept",
			wantSummary: "the summary",
		},
	}

	for _, testCase := range testCases {
		test.Run(testCase.name, func(test *testing.T) {
			history, summary := buildHistory(withRecord(records, testCase.compaction))
			var described []string

			for _, message := range history {
				content := message.Content

				if message.Role == "tool" {
					content = "kept"

					if message.Content == prunedResult {
						content = "pruned"
					}
				}

				described = append(described, message.Role+":"+content)
			}

			if got := strings.Join(described, " "); got != testCase.wantHistory {
				test.Errorf("history %q, want %q", got, testCase.wantHistory)
			}

			if summary != testCase.wantSummary {
				test.Errorf("summary %q, want %q", summary, testCase.wantSummary)
			}
		})
	}
}

// newCompactionAgent returns an agent whose context of 1,000 tokens is 85%
// full with the given records, a counter of the calls made to the model,
// which answers every call with the text "the summary", and the project
// directory.
func newCompactionAgent(test *testing.T, records []Record) (*Agent, *int, string) {
	modelCalls := 0

	modelServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if serveTestSideCalls(response, request) {
			return
		}

		modelCalls++
		fmt.Fprint(response, "data: {\"choices\":[{\"delta\":{\"content\":\"the summary\"}}]}\n\ndata: [DONE]\n\n")
	}))

	test.Cleanup(modelServer.Close)

	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	for _, record := range records {
		session.Append(record)
	}

	agent := NewAgent(&Client{BaseURL: modelServer.URL}, directory, "system prompt", session, records, func(Event) {})
	agent.contextSize = 1000
	agent.count.tokens = 850

	return agent, &modelCalls, directory
}

func TestCompactionPrunes(test *testing.T) {
	agent, modelCalls, _ := newCompactionAgent(test, []Record{
		textRecord("user", "first question"),
		toolResult("first", 20_000),
		toolResult("second", 20_000),
		toolResult("third", 20_000),
		textRecord("user", "second question"),
	})

	if err := agent.compactIfNeeded(context.Background()); err != nil {
		test.Fatal(err)
	}

	compaction := agent.records[len(agent.records)-1]

	if compaction.Role != "compaction" || compaction.PruneBefore != 3 || compaction.Content != "" {
		test.Errorf("compaction record %+v", compaction)
	}

	if *modelCalls != 0 {
		test.Errorf("the model was called %d times although pruning was enough", *modelCalls)
	}

	if agent.history[1].Content != prunedResult || agent.history[3].Content == prunedResult {
		test.Errorf("the wrong results were pruned")
	}

	if agent.count.tokens >= 600 || agent.estimatedTokens() != agent.count.tokens {
		test.Errorf("tokens after pruning: %d used, %d estimated", agent.count.tokens, agent.estimatedTokens())
	}

	// A second look finds nothing more to do.
	recordCount := len(agent.records)

	if err := agent.compactIfNeeded(context.Background()); err != nil || len(agent.records) != recordCount {
		test.Errorf("compacted again: %d records, error %v", len(agent.records), err)
	}
}

func TestCompactionSummarises(test *testing.T) {
	agent, modelCalls, directory := newCompactionAgent(test, []Record{
		textRecord("user", "first question"),
		textRecord("assistant", strings.Repeat("a long answer ", 5_000)),
		textRecord("user", "second question"),
	})

	if err := agent.compactIfNeeded(context.Background()); err != nil {
		test.Fatal(err)
	}

	compaction := agent.records[len(agent.records)-1]

	if compaction.Content != "the summary" || compaction.KeepFrom != 2 {
		test.Errorf("compaction record %+v", compaction)
	}

	if *modelCalls != 1 {
		test.Errorf("the model was called %d times, want 1", *modelCalls)
	}

	if len(agent.history) != 1 || agent.history[0].Content != "second question" {
		test.Errorf("history after the summary: %+v", agent.history)
	}

	if !strings.HasSuffix(agent.fullSystemPrompt(), "the summary") {
		test.Errorf("the system prompt does not end with the summary: %q", agent.fullSystemPrompt())
	}

	// Opening the project again gives the model the same view.
	_, storedRecords, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	reopenedAgent := NewAgent(&Client{}, directory, "system prompt", nil, storedRecords, func(Event) {})

	if len(reopenedAgent.history) != 1 || reopenedAgent.summary != "the summary" || reopenedAgent.count.tokens != agent.count.tokens {
		test.Errorf("reopened: history %+v, summary %q, tokens %d", reopenedAgent.history, reopenedAgent.summary, reopenedAgent.count.tokens)
	}
}

func TestNoCompactionBelowTheLimit(test *testing.T) {
	agent, _, _ := newCompactionAgent(test, []Record{
		textRecord("user", "first question"),
		toolResult("first", 60_000),
	})

	agent.count.tokens = 700

	if err := agent.compactIfNeeded(context.Background()); err != nil || len(agent.records) != 2 {
		test.Errorf("compacted at 70%%: %d records, error %v", len(agent.records), err)
	}
}

// twoTurns is a conversation of two questions and their answers.
func twoTurns() []Record {
	return []Record{
		textRecord("user", "first question"),
		textRecord("assistant", "first answer"),
		textRecord("user", "second question"),
		textRecord("assistant", "second answer"),
	}
}

func TestManualCompaction(test *testing.T) {
	agent, modelCalls, _ := newCompactionAgent(test, twoTurns())

	// Far below the limit: only the user asking makes this happen.
	agent.count.tokens = 300

	if err := agent.Compact(context.Background()); err != nil {
		test.Fatal(err)
	}

	compaction := agent.records[len(agent.records)-1]

	// Between turns the whole conversation is summarised, the last turn too.
	if compaction.Content != "the summary" || compaction.KeepFrom != 4 || *modelCalls != 1 {
		test.Errorf("compaction record %+v after %d model calls", compaction, *modelCalls)
	}

	if len(agent.history) != 0 || agent.summary != "the summary" {
		test.Errorf("after compacting: %d messages, summary %q", len(agent.history), agent.summary)
	}

	// Asking again, with nothing new said, changes nothing.
	if err := agent.Compact(context.Background()); err == nil || len(agent.records) != 5 || *modelCalls != 1 {
		test.Errorf("second compaction: error %v, %d records, %d model calls", err, len(agent.records), *modelCalls)
	}
}

func TestCompactAndArchive(test *testing.T) {
	agent, modelCalls, directory := newCompactionAgent(test, twoTurns())

	agent.count.tokens = 300

	records, err := agent.CompactAndArchive(context.Background())

	if err != nil {
		test.Fatal(err)
	}

	// The new session holds only the summary, in the file as in memory.
	if len(records) != 1 || records[0].Role != "compaction" || records[0].Content != "the summary" || *modelCalls != 1 {
		test.Fatalf("new session %+v after %d model calls", records, *modelCalls)
	}

	_, reopened, err := OpenSession(directory)

	if err != nil || len(reopened) != 1 || reopened[0].Content != "the summary" {
		test.Errorf("reopened session %+v, error %v", reopened, err)
	}

	if len(agent.history) != 0 || agent.summary != "the summary" {
		test.Errorf("after archiving: %d messages, summary %q", len(agent.history), agent.summary)
	}

	archivePattern := filepath.Join(directory, ".focus", archiveDirectory, "session-*.jsonl")
	archived, _ := filepath.Glob(archivePattern)

	if len(archived) != 1 {
		test.Errorf("%d archived sessions, want 1", len(archived))
	}

	// With nothing said since, there is nothing to summarise, and nothing
	// is archived.
	if _, err := agent.CompactAndArchive(context.Background()); err == nil {
		test.Error("a second Compact and Archive should fail")
	}

	archived, _ = filepath.Glob(archivePattern)

	if len(archived) != 1 || len(agent.records) != 1 {
		test.Errorf("after the refused second: %d archived, %d records", len(archived), len(agent.records))
	}
}

// A turn that grows past the summary mark after its earlier part was
// summarised does not have that same part summarised again each round.
func TestNoSecondSummaryInATurn(test *testing.T) {
	agent, modelCalls, _ := newCompactionAgent(test, []Record{
		textRecord("user", "first question"),
		textRecord("assistant", strings.Repeat("a long answer ", 5_000)),
		textRecord("user", "second question"),
	})

	if err := agent.compactIfNeeded(context.Background()); err != nil || *modelCalls != 1 {
		test.Fatalf("first compaction: %d model calls, error %v", *modelCalls, err)
	}

	agent.record(textRecord("assistant", strings.Repeat("the turn goes on ", 5_000)))
	agent.count = tokenCount{tokens: 850, bytes: promptBytes(agent.fullSystemPrompt(), agent.history, agent.offeredTools())}

	if err := agent.compactIfNeeded(context.Background()); err != nil {
		test.Fatal(err)
	}

	if *modelCalls != 1 {
		test.Errorf("the summarised part was summarised again: %d model calls", *modelCalls)
	}
}

// A summary the user asked for is kept even when it is longer than what it
// replaces, so Compact and Archive goes ahead.
func TestAskedSummaryLongerThanBefore(test *testing.T) {
	agent, _, _ := newCompactionAgent(test, twoTurns())
	agent.count.tokens = 300

	if err := agent.Compact(context.Background()); err != nil {
		test.Fatal(err)
	}

	agent.record(textRecord("user", "hi"))
	agent.record(textRecord("assistant", "hello"))

	longSummary := strings.Repeat("a longer summary ", 50)

	longServer := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if serveTestSideCalls(response, request) {
			return
		}

		fmt.Fprintf(response, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", longSummary)
	}))
	defer longServer.Close()

	agent.client = &Client{BaseURL: longServer.URL}

	records, err := agent.CompactAndArchive(context.Background())

	if err != nil || len(records) != 1 || records[0].Content != longSummary {
		test.Errorf("new session %+v, error %v", records, err)
	}
}
