package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	tools "github.com/patrickMelo/focus-tools/package"
)

// ApprovalConfig holds the rules for calls that run without asking. Each
// rule is a tool's name, then optionally a pattern for what the call acts
// on: the command for focus__shell, the path for the file tools, the URL for
// focus__fetch. A * in either matches anything. Rules apply in a trusted
// folder only, since the config file comes with the folder.
//
//	focus__edit               every edit in the project
//	focus__shell go test *    go test with any arguments
//	focus__read ~/go/pkg/*    reads in the Go module cache
//	focus__web_search         every web search
//	demo__*                   every tool of the MCP server demo
type ApprovalConfig struct {
	Allow []string `json:"allow"`
}

// A shell command with one of these is several commands, or more than the
// command its rule names: go test * must not also allow go test x; rm -rf ~.
// Such a command always asks.
var compoundShellMarks = []string{";", "&", "|", "`", "$(", ">", "<", "\n"}

// approvalRule is one rule, split into the tool's name and the pattern for
// its subject. An empty pattern allows every call of the tool.
type approvalRule struct {
	toolPattern    string
	subjectPattern string
}

func parseApprovalRule(text string) (approvalRule, error) {
	toolPattern, subjectPattern, _ := strings.Cut(strings.TrimSpace(text), " ")

	if toolPattern == "" {
		return approvalRule{}, fmt.Errorf("an empty rule; write a tool's name, as in: focus__shell go test *")
	}

	for _, character := range toolPattern {
		isNameCharacter := character == '_' || character == '-' || character == '.' || character == '*' ||
			(character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9')

		if !isNameCharacter {
			return approvalRule{}, fmt.Errorf("%q does not start with a tool's name; write one first, as in: focus__shell go test *", text)
		}
	}

	subjectPattern = strings.TrimSpace(subjectPattern)

	// A tool that acts on nothing a rule can name gives no subject to
	// match, so such a rule would never apply and every call would still ask.
	if subjectPattern != "" && !strings.Contains(toolPattern, "*") && !hasSubjects(toolPattern) {
		return approvalRule{}, fmt.Errorf("%q names what %s acts on, but a rule for it can only name the whole tool; write just: %s", text, toolPattern, toolPattern)
	}

	return approvalRule{toolPattern: toolPattern, subjectPattern: subjectPattern}, nil
}

// checkApprovalRules returns the rules as they are kept, each trimmed and
// the empty ones dropped, or what is wrong with the first bad one.
func checkApprovalRules(rules []string) ([]string, error) {
	kept := []string{}

	for _, rule := range rules {
		if strings.TrimSpace(rule) == "" {
			continue
		}

		if _, err := parseApprovalRule(rule); err != nil {
			return nil, err
		}

		kept = append(kept, strings.TrimSpace(rule))
	}

	return kept, nil
}

// isAllowedByRules reports whether a rule lets the call run without asking.
func isAllowedByRules(rules []string, directory string, call ToolCall) bool {
	if changesInstructions(directory, call) {
		return false
	}

	subjects, isPath := callSubjects(directory, call)

	for _, text := range rules {
		rule, err := parseApprovalRule(text)

		if err != nil || !matchesPattern(rule.toolPattern, call.Name) {
			continue
		}

		if rule.subjectPattern == "" {
			return true
		}

		pattern := rule.subjectPattern

		if isPath {
			pattern = absolutePattern(directory, pattern)
		}

		if len(subjects) > 0 && allMatch(pattern, subjects) {
			return true
		}
	}

	return false
}

// changesInstructions reports whether a call could change AGENTS.md, the
// instructions the model takes as the owner's. Such a call always asks: no
// rule covers it, and Always Allow offers none, so the model cannot rewrite
// its own instructions unseen. A shell command that names the file asks
// too, as an allowed sed or tee could write it, and so does an MCP tool's
// call that names it, as a server's own file tools could. A call that
// reaches the file without naming it is beyond what a rule check can see.
func changesInstructions(directory string, call ToolCall) bool {
	// Only a tool Focus has is its own: an MCP server named focus_ offers
	// tools whose names start with focus__ too.
	if call.Name == shellTool.Name || findTool(call.Name) == nil {
		return namesInstructions(call.Arguments)
	}

	// Arguments that do not check name no subjects, so the text decides:
	// such a call is refused before it runs, but this check must not count
	// on that.
	prepared, isPrepared := commandCall(call)

	if !isPrepared {
		return isRunByLibrary(call.Name) && namesInstructions(call.Arguments)
	}

	if prepared.Command.Effect == tools.Reads {
		return false
	}

	subjects, _ := commandSubjects(directory, prepared)
	instructionsPath := realPath(directory, instructionsFileName)

	return slices.Contains(subjects, instructionsPath)
}

// namesInstructions reports whether any text in a call's arguments names
// AGENTS.md once decoded: JSON can spell the name with escapes such as
// AGENTS\u002emd, which the raw text would not show.
func namesInstructions(rawArguments string) bool {
	var arguments any

	if json.Unmarshal([]byte(rawArguments), &arguments) != nil {
		return strings.Contains(rawArguments, instructionsFileName)
	}

	return anyTextContains(arguments, instructionsFileName)
}

// anyTextContains looks through decoded JSON, keys included.
func anyTextContains(value any, wanted string) bool {
	switch typed := value.(type) {
	case string:
		return strings.Contains(typed, wanted)

	case []any:
		return slices.ContainsFunc(typed, func(item any) bool { return anyTextContains(item, wanted) })

	case map[string]any:
		for key, item := range typed {
			if strings.Contains(key, wanted) || anyTextContains(item, wanted) {
				return true
			}
		}
	}

	return false
}

func allMatch(pattern string, subjects []string) bool {
	for _, subject := range subjects {
		if subject == "" || !matchesPattern(pattern, subject) {
			return false
		}
	}

	return true
}

// callSubjects is what a call acts on, which a rule's pattern must match
// every one of, and whether they are paths. A shell command made of several
// has none, so it matches no pattern.
func callSubjects(directory string, call ToolCall) ([]string, bool) {
	if prepared, isCommand := commandCall(call); isCommand {
		return commandSubjects(directory, prepared)
	}

	return nil, false
}

// hasSubjects reports whether rules for a tool can name what it acts on;
// Always Allow offers a rule for one of them only when it can name it
// exactly. A built-in command says so in its arguments.
func hasSubjects(toolName string) bool {
	if tool := findTool(toolName); tool != nil && tool.Command != nil {
		return tool.Command.HasOwnSubjects || slices.ContainsFunc(tool.Command.Parameters, func(parameter tools.Parameter) bool { return parameter.Subject })
	}

	return slices.Contains([]string{"focus__shell", "focus__edit", "focus__write", "focus__delete", "focus__move"}, toolName)
}

// realPath is the absolute, clean path a call names, or empty. Focus never
// follows a link, and the tools refuse a path through one, so this is where
// the call acts.
func realPath(directory, path string) string {
	resolved, err := resolvePath(directory, path)

	if err != nil {
		return ""
	}

	return resolved
}

// absolutePattern makes a path pattern absolute as the paths it is matched
// against are: ~ is the home folder, and a relative one is in the project.
func absolutePattern(directory, pattern string) string {
	if home, err := os.UserHomeDir(); err == nil && (pattern == "~" || strings.HasPrefix(pattern, "~/")) {
		pattern = home + pattern[1:]
	}

	if !filepath.IsAbs(pattern) {
		pattern = filepath.Join(directory, pattern)
	}

	return pattern
}

// matchesPattern reports whether text matches a pattern in which * stands
// for any run of characters, slashes and spaces included.
func matchesPattern(pattern, text string) bool {
	parts := strings.Split(pattern, "*")

	if len(parts) == 1 {
		return pattern == text
	}

	if !strings.HasPrefix(text, parts[0]) {
		return false
	}

	text = text[len(parts[0]):]

	for _, part := range parts[1 : len(parts)-1] {
		position := strings.Index(text, part)

		if position < 0 {
			return false
		}

		text = text[position+len(part):]
	}

	return strings.HasSuffix(text, parts[len(parts)-1])
}

// suggestedRule is the rule Always Allow adds for a call: exactly this
// command, path or URL, or the whole tool for one without a subject. A
// shell command made of several has none, as no rule could match it.
func suggestedRule(directory string, call ToolCall) string {
	if changesInstructions(directory, call) {
		return ""
	}

	if !hasSubjects(call.Name) {
		return call.Name
	}

	subjects, isPath := callSubjects(directory, call)

	// A move has two paths, which one exact rule cannot name.
	if len(subjects) != 1 || subjects[0] == "" {
		return ""
	}

	subject := subjects[0]

	if isPath {
		subject = shortenPathForRule(directory, subject)
	}

	// A * in the subject would be read as a pattern; such a call asks.
	if strings.Contains(subject, "*") {
		return ""
	}

	return call.Name + " " + subject
}

// shortenPathForRule writes a path in the project relative to it, and one
// in the home folder from ~, so that rules read as the user would write them.
func shortenPathForRule(directory, path string) string {
	if relative, isInside := strings.CutPrefix(path, directory+string(filepath.Separator)); isInside {
		return relative
	}

	return shortenHome(path)
}
