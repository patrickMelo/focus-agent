package main

// SessionStats are the session's numbers the Session popup shows, counted
// from its records: on load, and as each one is written, so a reload, a
// rewind or a compaction keeps them right. Archive, and Compact and
// Archive, start them again.
type SessionStats struct {
	WorkMs int64 `json:"work_ms"`

	// The user's messages, handoffs and continues: each starts a turn.
	Turns int `json:"turns"`

	// Every reply the model server sent, a compaction's summary included.
	ModelCalls    int `json:"model_calls"`
	SubagentCalls int `json:"subagent_calls"`

	ToolCalls     int `json:"tool_calls"`
	DeniedCalls   int `json:"denied_calls"`
	SubagentTasks int `json:"subagent_tasks"`

	Compactions int `json:"compactions"`
	Summaries   int `json:"summaries"`

	// Processed is what the server read: the prompt less its cached part.
	ProcessedTokens int `json:"processed_tokens"`
	CachedTokens    int `json:"cached_tokens"`
	GeneratedTokens int `json:"generated_tokens"`

	// How long the replies took to generate, from each reply's speed, so
	// the average speed weighs a long reply more than a short one.
	GeneratingMs float64 `json:"generating_ms"`
}

func (stats *SessionStats) add(record Record) {
	stats.WorkMs += record.WorkMs

	switch record.Role {
	// A Continue without words of the user's is a turn of its own too.
	case "user", "continue":
		if record.Parent == "" {
			stats.Turns++
		}

	case "assistant":
		if record.Usage != nil {
			stats.addModelCall(*record.Usage)

			if record.Parent != "" {
				stats.SubagentCalls++
			}
		}

		for _, call := range record.ToolCalls {
			if call.Name == subagentToolName {
				stats.SubagentTasks++
			}
		}

	case "tool":
		stats.ToolCalls++

		if record.Content == deniedResult || record.Content == deniedSwitchResult {
			stats.DeniedCalls++
		}

	case "compaction":
		// Compact and Archive starts the new session from a copy of its
		// summary, which keeps every record from the first and made no
		// model call: that compaction was the archived session's, and it
		// was counted there.
		if record.Content != "" && record.KeepFrom == 0 && record.SummaryUsage == nil {
			break
		}

		stats.Compactions++

		if record.Content != "" {
			stats.Summaries++
		}

		if record.SummaryUsage != nil {
			stats.addModelCall(*record.SummaryUsage)
		}
	}
}

func (stats *SessionStats) addModelCall(usage Usage) {
	stats.ModelCalls++
	stats.ProcessedTokens += max(usage.PromptTokens-usage.CachedTokens, 0)
	stats.CachedTokens += usage.CachedTokens
	stats.GeneratedTokens += usage.CompletionTokens

	if usage.TokensPerSecond > 0 {
		stats.GeneratingMs += float64(usage.CompletionTokens) / usage.TokensPerSecond * 1000
	}
}

func (agent *Agent) statsEvent() Event {
	stats := agent.stats
	return Event{Type: "session_stats", Stats: &stats}
}
