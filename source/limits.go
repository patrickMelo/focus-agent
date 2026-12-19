package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sync/atomic"
	"time"
)

// LimitsConfig is the limits key of the config file: how long a turn may
// run, when the conversation is compacted, the model's temperature and
// reply length, and how much the tools may take and return.
type LimitsConfig struct {
	MaxRounds      int `json:"max_rounds"`      // model calls in one turn; Continue starts another
	SubagentRounds int `json:"subagent_rounds"` // model calls in one subagent's task
	CompactAt      int `json:"compact_at"`      // percent of the context at which compaction starts

	// Sent with every request to the model. None leaves it to the model
	// server, which takes it from its command line or the model's file, as
	// the model's makers recommend; a low one makes a thinking model loop.
	Temperature *float64 `json:"temperature"`

	ReplyTokens     int `json:"reply_tokens"`      // the longest reply, so that a reasoning loop ends
	ShellTimeout    int `json:"shell_timeout"`     // seconds a command may run
	OutputKB        int `json:"output_kb"`         // the most a tool's result holds
	ReadLines       int `json:"read_lines"`        // lines focus__read returns when the model gives no limit
	SearchResults   int `json:"search_results"`    // results focus__web_search returns
	MCPStartTimeout int `json:"mcp_start_timeout"` // seconds an MCP server has to start, unless it sets its own
	MCPCallTimeout  int `json:"mcp_call_timeout"`  // seconds an MCP tool call may take, unless its server sets its own
}

// limitRange is one whole-number limit: its allowed values, its default,
// and how the error names it.
type limitRange struct {
	field        func(*LimitsConfig) *int
	low, high    int
	defaultValue int
	description  string
}

var limitRanges = []limitRange{
	{func(limits *LimitsConfig) *int { return &limits.MaxRounds }, 5, 500, 50, "the model calls per turn"},
	{func(limits *LimitsConfig) *int { return &limits.SubagentRounds }, 5, 200, 25, "the model calls per subagent task"},

	// Compaction must start well before contextFullAt, where a turn stops,
	// so that the summary has room to be written.
	{func(limits *LimitsConfig) *int { return &limits.CompactAt }, 40, 85, 80, "the share of the context to compact at, in percent,"},
	{func(limits *LimitsConfig) *int { return &limits.ReplyTokens }, 1024, 262144, 32768, "the reply limit, in tokens,"},
	{func(limits *LimitsConfig) *int { return &limits.ShellTimeout }, 10, 3600, 120, "the command time limit, in seconds,"},
	{func(limits *LimitsConfig) *int { return &limits.OutputKB }, 2, 64, 8, "the tool output limit, in KB,"},
	{func(limits *LimitsConfig) *int { return &limits.ReadLines }, 50, 5000, 500, "the lines a read returns"},
	{func(limits *LimitsConfig) *int { return &limits.SearchResults }, 1, 20, 8, "the web search results"},
	{func(limits *LimitsConfig) *int { return &limits.MCPStartTimeout }, 5, 600, 90, "the MCP start time limit, in seconds,"},
	{func(limits *LimitsConfig) *int { return &limits.MCPCallTimeout }, 5, 3600, 120, "the MCP call time limit, in seconds,"},
}

const (
	maxTemperature = 2.0

	// Pruning that leaves more than compact_at less this many percent is
	// followed by a summary.
	summaryMargin = 20

	// A skill's instructions are cut to this size when loaded, whatever the
	// output limit, so that a lower limit does not cut skills short.
	skillOutputBytes = 8 * 1024
)

func defaultLimits() LimitsConfig {
	var limits LimitsConfig

	for _, limit := range limitRanges {
		*limit.field(&limits) = limit.defaultValue
	}

	return limits
}

// isValidTemperature takes none, for the server's own, or one in range.
func isValidTemperature(temperature *float64) bool {
	return temperature == nil || (*temperature >= 0 && *temperature <= maxTemperature && !math.IsNaN(*temperature))
}

func (limits LimitsConfig) check() error {
	for _, limit := range limitRanges {
		if value := *limit.field(&limits); value < limit.low || value > limit.high {
			return fmt.Errorf("%s must be between %d and %d", limit.description, limit.low, limit.high)
		}
	}

	if !isValidTemperature(limits.Temperature) {
		return fmt.Errorf("the temperature must be between 0 and %g", maxTemperature)
	}

	return nil
}

// withDefaults keeps a value no page could save from being used, limit by
// limit.
func (limits LimitsConfig) withDefaults() LimitsConfig {
	for _, limit := range limitRanges {
		if value := limit.field(&limits); *value < limit.low || *value > limit.high {
			*value = limit.defaultValue
		}
	}

	if !isValidTemperature(limits.Temperature) {
		limits.Temperature = nil
	}

	return limits
}

// The limits in use. They are the process's, as Focus serves one project
// and both profiles share every setting, and tools run without an agent.
// They are held whole and taken without a lock, so a change applies to a
// running turn from its next round, and to the next tool call.
var limitsInUse atomic.Pointer[LimitsConfig]

func init() {
	setLimits(defaultLimits())
}

func setLimits(limits LimitsConfig) {
	limitsInUse.Store(&limits)
}

func currentLimits() LimitsConfig {
	return *limitsInUse.Load()
}

func outputLimit() int {
	return currentLimits().OutputKB * 1024
}

func shellTimeout() time.Duration {
	return time.Duration(currentLimits().ShellTimeout) * time.Second
}

// temperature is the one to send, or nil to leave it to the server. The
// limits in use are never changed in place, so sharing the pointer is safe.
func temperature() *float64 {
	return currentLimits().Temperature
}

// compactAt is the share of the context above which compaction starts.
func compactAt() float64 {
	return float64(currentLimits().CompactAt) / 100
}

// summariseAt is the share of the context that pruning must get below, or
// a summary follows.
func summariseAt() float64 {
	return float64(currentLimits().CompactAt-summaryMargin) / 100
}

// handleLimits takes the limits the page changed.
func (app *App) handleLimits(response http.ResponseWriter, request *http.Request) {
	var limits LimitsConfig

	if err := json.NewDecoder(request.Body).Decode(&limits); err != nil {
		http.Error(response, "the limits are not valid JSON", http.StatusBadRequest)
		return
	}

	if err := limits.check(); err != nil {
		http.Error(response, err.Error(), http.StatusBadRequest)
		return
	}

	app.saveSetting(response, "limits", limits, Event{Type: "limits", Limits: &limits}, func() {
		app.config.Limits = limits
		setLimits(limits)
	})
}
