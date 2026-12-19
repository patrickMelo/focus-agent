package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestLimitsConfig(test *testing.T) {
	directory := test.TempDir()

	// By default the temperature is the model server's own.
	if config, _ := loadConfig(directory); config.Limits != defaultLimits() || config.Limits.Temperature != nil || config.Limits.MaxRounds != 50 || config.Limits.ReplyTokens != 32768 {
		test.Errorf("default %+v", config.Limits)
	}

	zero := 0.0
	saved := defaultLimits()
	saved.MaxRounds, saved.Temperature, saved.OutputKB = 120, &zero, 16
	saveConfigKey(directory, "limits", saved)

	if config, _ := loadConfig(directory); config.Limits.withDefaults().MaxRounds != 120 || config.Limits.Temperature == nil || *config.Limits.Temperature != 0 {
		test.Errorf("saved %+v, loaded %+v", saved, config.Limits)
	}

	// A key the file leaves out keeps its default.
	os.WriteFile(configPathIn(directory), []byte(`{"limits": {"max_rounds": 70}}`), 0o644)

	if config, _ := loadConfig(directory); config.Limits.MaxRounds != 70 || config.Limits.Temperature != nil || config.Limits.ReadLines != 500 {
		test.Errorf("a partial key loaded as %+v", config.Limits)
	}

	// A bad value falls back on its own; the others are kept.
	tooHot := 9.0
	broken := saved
	broken.ReadLines, broken.Temperature = 3, &tooHot

	if loaded := broken.withDefaults(); loaded.ReadLines != 500 || loaded.Temperature != nil || loaded.MaxRounds != 120 {
		test.Errorf("invalid values were kept: %+v", loaded)
	}

	for _, change := range []func(*LimitsConfig){
		func(limits *LimitsConfig) { limits.MaxRounds = 4 },
		func(limits *LimitsConfig) { limits.CompactAt = 86 },
		func(limits *LimitsConfig) { below := -0.1; limits.Temperature = &below },
		func(limits *LimitsConfig) { limits.ReplyTokens = 100 },
		func(limits *LimitsConfig) { limits.OutputKB = 1 },
		func(limits *LimitsConfig) { limits.MCPCallTimeout = 4000 },
	} {
		invalid := defaultLimits()
		change(&invalid)

		if invalid.check() == nil {
			test.Errorf("%+v was accepted", invalid)
		}
	}
}

// The page's change is saved beside the other keys and reaches the agent
// and the tools at once; an invalid one is refused and changes nothing.
func TestHandleLimits(test *testing.T) {
	directory := test.TempDir()
	os.MkdirAll(directory+"/.focus", 0o755)
	os.WriteFile(configPathIn(directory), []byte(`{"unknown_key": 1}`), 0o644)
	test.Cleanup(func() { setLimits(defaultLimits()) })

	agent := NewAgent(nil, directory, "prompt", nil, nil, func(Event) {})
	app := &App{directory: directory, hub: NewHub(""), agent: agent, agents: map[string]*Agent{buildProfile: agent}}
	body := `{"max_rounds": 30, "subagent_rounds": 10, "compact_at": 60, "temperature": 0.7, "reply_tokens": 4096, "shell_timeout": 600, "output_kb": 4, "read_lines": 200, "search_results": 5, "mcp_start_timeout": 30, "mcp_call_timeout": 300}`

	recorder := httptest.NewRecorder()
	app.handleLimits(recorder, httptest.NewRequest("POST", "/limits", strings.NewReader(body)))

	if limits := currentLimits(); recorder.Code != http.StatusNoContent || limits.MaxRounds != 30 || limits.SubagentRounds != 10 || compactAt() != 0.6 || summariseAt() != 0.4 || *temperature() != 0.7 || limits.ReplyTokens != 4096 {
		test.Errorf("code %d, limits %+v", recorder.Code, currentLimits())
	}

	if outputLimit() != 4096 || shellTimeout() != 10*time.Minute || currentLimits().ReadLines != 200 || currentLimits().SearchResults != 5 {
		test.Errorf("tool limits: output %d, shell %v", outputLimit(), shellTimeout())
	}

	if (MCPServerConfig{}).callTimeout() != 5*time.Minute || (MCPServerConfig{CallTimeout: 20}).callTimeout() != 20*time.Second || (MCPServerConfig{}).startTimeout() != 30*time.Second {
		test.Error("an MCP server's own time limit does not win over the default")
	}

	if data, _ := os.ReadFile(configPathIn(directory)); !strings.Contains(string(data), "unknown_key") || !strings.Contains(string(data), `"max_rounds": 30`) {
		test.Errorf("config %s", data)
	}

	recorder = httptest.NewRecorder()
	app.handleLimits(recorder, httptest.NewRequest("POST", "/limits", strings.NewReader(strings.Replace(body, `0.7`, `null`, 1))))

	if recorder.Code != http.StatusNoContent || temperature() != nil {
		test.Errorf("no temperature: code %d", recorder.Code)
	}

	recorder = httptest.NewRecorder()
	app.handleLimits(recorder, httptest.NewRequest("POST", "/limits", strings.NewReader(strings.Replace(body, `"max_rounds": 30`, `"max_rounds": 1`, 1))))

	if recorder.Code != http.StatusBadRequest || currentLimits().MaxRounds != 30 {
		test.Errorf("an invalid change: code %d, rounds %d", recorder.Code, currentLimits().MaxRounds)
	}
}

// A lower output limit cuts tool output, but never a skill.
func TestOutputLimit(test *testing.T) {
	test.Cleanup(func() { setLimits(defaultLimits()) })

	limits := defaultLimits()
	limits.OutputKB = 2
	setLimits(limits)

	var output cappedBuffer
	output.Write([]byte(strings.Repeat("x", 5000)))

	if result := output.String(); !strings.Contains(result, "omitted") || len(result) > 2200 {
		test.Errorf("%d bytes kept", len(result))
	}

	projectDirectory := test.TempDir()
	skillStore = NewSkillStore(projectDirectory, SkillsConfig{})
	test.Cleanup(func() { skillStore = nil })

	longInstructions := strings.Repeat("A line of a skill that is longer than the output limit.\n", 80) + "The last line."
	writeSkillFile(test, projectDirectory, "long", "---\nname: long\ndescription: Long.\n---\n\n"+longInstructions)

	if result := runTool(context.Background(), projectDirectory, ToolCall{Name: "focus__skill", Arguments: `{"name":"long"}`}); strings.Contains(result, "omitted") || !strings.HasSuffix(result, "The last line.") {
		test.Errorf("a skill was cut to the output limit: %d bytes, ends %q", len(result), result[max(0, len(result)-80):])
	}
}
