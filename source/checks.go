package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	tools "github.com/patrickMelo/focus-tools/package"
)

// Checks on the model's calls before they run, for the mistakes small
// models make most: a tool or argument under another name, editing a file
// from memory, writing a placeholder for code it leaves out, and making the
// same call again and again.

const (
	// A call is refused when it is the same as this many calls just before
	// it, or when the same call already failed this many times in the turn.
	maxSameCallsInARow  = 2
	maxSameCallFailures = 2
)

// repeatRefusal starts the result of a call refused as a repeat. It did not
// fail, so it does not count as a failure: the same call must work again
// once something changed.
const repeatRefusal = "Error: you made this exact call"

// toolNameAliases are names models know from other agents, for the tool
// that does the same here.
var toolNameAliases = map[string]string{
	"read": "focus__read", "read_file": "focus__read", "view": "focus__read", "cat": "focus__read", "open": "focus__read", "view_file": "focus__read",
	"bash": "focus__shell", "shell": "focus__shell", "run": "focus__shell", "exec": "focus__shell", "execute": "focus__shell", "terminal": "focus__shell", "run_command": "focus__shell", "run_shell": "focus__shell",
	"grep": "focus__search", "rg": "focus__search", "search": "focus__search", "search_files": "focus__search", "find": "focus__search", "grep_search": "focus__search",
	"ls": "focus__list", "list": "focus__list", "list_files": "focus__list", "list_dir": "focus__list", "list_directory": "focus__list", "glob": "focus__list",
	"edit": "focus__edit", "edit_file": "focus__edit", "str_replace": "focus__edit", "replace": "focus__edit", "str_replace_editor": "focus__edit",
	"write": "focus__write", "write_file": "focus__write", "create_file": "focus__write",
	"fetch": "focus__fetch", "web_fetch": "focus__fetch", "browse": "focus__fetch", "open_url": "focus__fetch", "curl": "focus__fetch",
	"web_search": "focus__web_search", "search_web": "focus__web_search", "google": "focus__web_search", "websearch": "focus__web_search",
	"move": "focus__move", "mv": "focus__move", "rename": "focus__move", "move_file": "focus__move",
	"delete": "focus__delete", "rm": "focus__delete", "remove": "focus__delete", "delete_file": "focus__delete",
	"skill": "focus__skill", "load_skill": "focus__skill", "skill_load": "focus__skill",
	"task": "focus__subagent", "agent": "focus__subagent", "subagent": "focus__subagent", "run_subagent": "focus__subagent",
}

// offeredToolNames are the names of the tools the model was offered this
// turn: a subagent's, when parent names its call, as it has fewer.
func (agent *Agent) offeredToolNames(parent string) []string {
	schemas := agent.tools

	if parent != "" {
		schemas = agent.subagentTools()
	}

	var names []string

	for _, schema := range schemas {
		if name := schemaToolName(schema); name != "" {
			names = append(names, name)
		}
	}

	return names
}

// unknownToolResult says which offered tool the model probably meant: one
// it knows from elsewhere, or the same name with focus__ or the MCP
// separator written differently.
func (agent *Agent) unknownToolResult(name, parent string) string {
	result := fmt.Sprintf("Error: there is no tool %q.", name)
	offered := agent.offeredToolNames(parent)

	if guess := guessToolName(name, offered); guess != "" {
		return result + fmt.Sprintf(" Did you mean %s? Call it with its own arguments.", guess)
	}

	return result + " Use only the tools you are offered."
}

func guessToolName(name string, offered []string) string {
	plain := strings.ToLower(strings.TrimSpace(name))
	plain = strings.TrimPrefix(plain, "functions.")

	for _, candidate := range []string{plain, builtInNamespace + mcpToolSeparator + plain, toolNameAliases[plain]} {
		if candidate != "" && slices.Contains(offered, candidate) {
			return candidate
		}
	}

	// The separator is often written as one underscore, or as a dot.
	squashed := squashToolName(plain)
	var matches []string

	for _, candidate := range offered {
		if squashToolName(candidate) == squashed {
			matches = append(matches, candidate)
		}
	}

	if len(matches) == 1 {
		return matches[0]
	}

	return ""
}

func squashToolName(name string) string {
	return strings.NewReplacer("_", "", "-", "", ".", "", ":", "").Replace(strings.ToLower(name))
}

// toolParameters reads a built-in tool's arguments from its schema: their
// types, and which are required.
func toolParameters(tool *Tool) (types map[string]string, required []string) {
	var schema struct {
		Function struct {
			Parameters struct {
				Properties map[string]struct {
					Type string `json:"type"`
				} `json:"properties"`
				Required []string `json:"required"`
			} `json:"parameters"`
		} `json:"function"`
	}

	json.Unmarshal(tool.Schema, &schema)
	types = map[string]string{}

	for name, property := range schema.Function.Parameters.Properties {
		types[name] = property.Type
	}

	return types, schema.Function.Parameters.Required
}

// checkArguments refuses a built-in tool's call with an argument it does
// not take or without one it needs, naming the arguments it does take. A
// whole number sent as text, or as 10.0, is accepted: the call comes back
// with it as a number.
func checkArguments(tool *Tool, rawArguments string) (string, error) {
	if strings.TrimSpace(rawArguments) == "" {
		rawArguments = "{}"
	}

	var arguments map[string]json.RawMessage

	if err := json.Unmarshal([]byte(rawArguments), &arguments); err != nil {
		var syntaxError *json.SyntaxError

		if errors.As(err, &syntaxError) {
			return "", fmt.Errorf("the arguments are not valid JSON: %v, at byte %d of %d. Send one JSON object, as in the tool's description: close every string and brace, and write a newline inside a string as \\n.", err, syntaxError.Offset, len(rawArguments))
		}

		return "", fmt.Errorf("the arguments must be a JSON object, as in the tool's description (%v).", err)
	}

	if arguments == nil {
		return "", fmt.Errorf("the arguments must be a JSON object, as in the tool's description.")
	}

	types, required := toolParameters(tool)
	names := make([]string, 0, len(types))

	for name := range types {
		names = append(names, name)
	}

	slices.Sort(names)
	takes := fmt.Sprintf("%s takes %s", tool.Name, strings.Join(names, ", "))

	if len(names) == 0 {
		takes = tool.Name + " takes no arguments"
	}

	var unknown []string

	for name := range arguments {
		if _, isKnown := types[name]; !isKnown {
			unknown = append(unknown, name)
		}
	}

	if len(unknown) > 0 {
		slices.Sort(unknown)
		return "", fmt.Errorf("%s has no argument %s; %s.", tool.Name, strings.Join(unknown, " or "), takes)
	}

	isChanged := false

	for name, value := range arguments {
		if types[name] != "integer" {
			continue
		}

		// Small models often fill the arguments they leave to the default
		// with null, which the tool reads as left out.
		if string(value) == "null" {
			delete(arguments, name)
			isChanged = true

			continue
		}

		if number, isWhole := wholeNumber(value); isWhole {
			if string(value) != strconv.Itoa(number) {
				arguments[name] = json.RawMessage(strconv.Itoa(number))
				isChanged = true
			}

			continue
		}

		return "", fmt.Errorf("%s must be a whole number, such as 10.", name)
	}

	// After the nulls are taken out, so that a needed one sent as null is
	// named as missing.
	for _, name := range required {
		if _, isGiven := arguments[name]; !isGiven {
			return "", fmt.Errorf("%s needs %s; %s.", tool.Name, name, takes)
		}
	}

	if !isChanged {
		return rawArguments, nil
	}

	encoded, _ := json.Marshal(arguments)

	return string(encoded), nil
}

// wholeNumber reads 10, 10.0 or "10" as 10.
func wholeNumber(value json.RawMessage) (int, bool) {
	var text string

	if json.Unmarshal(value, &text) == nil {
		value = json.RawMessage(strings.TrimSpace(text))
	}

	var number float64

	if json.Unmarshal(value, &number) != nil || number != float64(int(number)) {
		return 0, false
	}

	return int(number), true
}

// callLog is what one conversation, the main one or a subagent's, did with
// its calls in this turn. It covers the tools outside the library, such as
// MCP tools: the library refuses repeats of its own commands, and knows
// better when nothing changed.
type callLog struct {
	recent   []string       // the last calls, newest last
	failures map[string]int // how often each call failed
}

func callKey(call ToolCall) string {
	return call.Name + "\x00" + call.Arguments
}

// repeatedCallResult refuses a call the model keeps making: one that
// already failed maxSameCallFailures times in this turn, or the same as the
// calls just before it.
func (agent *Agent) repeatedCallResult(call ToolCall, parent string) string {
	log := agent.callLogs[parent]

	if log == nil {
		return ""
	}

	key := callKey(call)

	if log.failures[key] >= maxSameCallFailures {
		return fmt.Sprintf("Error: this exact call already failed %d times in this turn. Change the arguments or do something else; if you are stuck, tell the user what you tried.", log.failures[key])
	}

	if len(log.recent) >= maxSameCallsInARow && !slices.ContainsFunc(log.recent[len(log.recent)-maxSameCallsInARow:], func(recent string) bool { return recent != key }) {
		return fmt.Sprintf("%s %d times in a row, and nothing changed in between. Use the result you have, or do something else.", repeatRefusal, maxSameCallsInARow)
	}

	return ""
}

// forgetLooks forgets what one conversation was shown, once its results
// were pruned away: the model may need to look again.
func (agent *Agent) forgetLooks(parent string) {
	agent.conversations[parent].Forget()
}

// noteCall records a call and its result, for repeatedCallResult.
func (agent *Agent) noteCall(call ToolCall, result, parent string) {
	if agent.callLogs == nil {
		agent.callLogs = map[string]*callLog{}
	}

	log := agent.callLogs[parent]

	if log == nil {
		log = &callLog{failures: map[string]int{}}
		agent.callLogs[parent] = log
	}

	// A call that never ran changed nothing.
	if !hasRun(result) {
		return
	}

	// A tool the library does not run may have changed what its commands
	// show, even when it failed or stopped halfway.
	if !isRunByLibrary(call.Name) {
		agent.conversations[parent].Changed()
	}

	key := callKey(call)
	log.recent = append(log.recent, key)

	if len(log.recent) > maxSameCallsInARow {
		log.recent = log.recent[1:]
	}

	if strings.HasPrefix(result, "Error:") && !strings.HasPrefix(result, repeatRefusal) {
		log.failures[key]++
	}
}

// hasRun tells a call's result from the ones recorded in place of a call
// that was skipped, denied or stopped before it ran.
func hasRun(result string) bool {
	return !strings.HasPrefix(result, "Skipped:") && result != deniedResult && result != stoppedResult
}

// checkCall runs the checks in this file before a call is approved and
// run. It returns the call as it should run, with its arguments made exact,
// or the result that refuses it. For a built-in command it also returns the
// prepared call, which is the one that runs once approved.
func (agent *Agent) checkCall(call ToolCall, parent string) (ToolCall, *tools.Call, string) {
	var prepared *tools.Call

	if tool := findTool(call.Name); tool != nil && tool.Command != nil {
		caller := agent.commandCaller(parent)
		commandCall, refusal := prepareCommand(call, caller)

		if refusal != "" {
			return call, nil, refusal
		}

		call.Arguments = string(commandCall.Arguments)

		// Refused now, the user is not asked about a call that would only
		// be refused once approved.
		if err := checkBuiltinCommand(context.Background(), agent.directory, commandCall, caller); err != nil {
			return call, nil, problemText(err, caller)
		}

		prepared = &commandCall
	} else if tool != nil {
		arguments, err := checkArguments(tool, call.Arguments)

		if err != nil {
			return call, nil, "Error: " + err.Error()
		}

		call.Arguments = arguments
	}

	// The library refuses repeated calls of its own commands.
	if result := agent.repeatedCallResult(call, parent); result != "" && prepared == nil {
		return call, nil, result
	}

	return call, prepared, ""
}
