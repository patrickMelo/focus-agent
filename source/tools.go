package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	maxLineBytes = 2000
)

type Tool struct {
	Name          string
	Summary       string // what it does, on the Tools page
	Approval      string // whether it asks first, on the Tools page
	Schema        json.RawMessage
	NeedsApproval bool
	Run           func(ctx context.Context, directory string, rawArguments json.RawMessage) (string, error)
}

// tools are the built-in tools, each defined beside its code: focus__shell
// here, the file tools in files.go, the web tools in web.go, focus__skill
// in skills.go and focus__subagent in subagent.go. They are in the order the
// model has always seen them, as a new order would make its server read
// the whole conversation again.
var tools = []Tool{
	shellTool,
	fileReadTool,
	fileEditTool,
	fileWriteTool,
	skillTool,
	webSearchTool,
	webFetchTool,
	subagentTool,
	fileListTool,
	fileSearchTool,
	fileMoveTool,
	fileDeleteTool,
	switchTool,
}

var shellTool = Tool{
	Summary:       "Runs a command with your own rights.",
	Approval:      "Asks first.",
	Name:          "focus__shell",
	NeedsApproval: true,
	Run:           runShell,
	Schema: json.RawMessage(`{"type":"function","function":{
		"name":"focus__shell",
		"description":"Run a shell command in the project directory, to build, run tests or use git. Look at files with focus__list and focus__search instead. Each command starts in the project directory: cd and variables do not carry over to the next. Commands cannot read input, so pass flags such as -y. The command runs with the user's own rights.",
		"parameters":{"type":"object","properties":{
			"command":{"type":"string","description":"For example: go test ./..."}
		},"required":["command"]}}}`),
}

// offeredTools returns the tools of the current or last turn, or, before
// the first, those there are now.
func (agent *Agent) offeredTools() []json.RawMessage {
	if agent.tools == nil {
		agent.tools = agent.availableTools()
	}

	return agent.tools
}

// TryRefreshTools takes the tools there are now, for after the user changed
// the MCP servers, and sends the pages the context breakdown that follows.
// During a turn it does nothing: the next turn takes them anyway.
func (agent *Agent) TryRefreshTools() {
	if !agent.mutex.TryLock() {
		return
	}

	defer agent.mutex.Unlock()

	agent.tools = agent.availableTools()

	if contextEvent := agent.contextEvent(); contextEvent != nil {
		agent.emit(*contextEvent)
	}
}

// The tools of a folder the user has not trusted: they only look at the
// project. They change, run and send nothing, so a cloned repository can be
// looked at safely, and its files cannot reach the web.
var untrustedToolNames = []string{"focus__read", "focus__list", "focus__search"}

// ToolsConfig is the tools key of the config file.
type ToolsConfig struct {
	Disabled []string `json:"disabled"` // built-in tools the user turned off
}

func (agent *Agent) SetDisabledTools(names []string) {
	names = slices.Clone(names)
	agent.disabledTools.Store(&names)
}

func (agent *Agent) isToolDisabled(name string) bool {
	disabled := agent.disabledTools.Load()

	return disabled != nil && slices.Contains(*disabled, name)
}

// ToolInfo is what the page shows of a built-in tool. The page takes the
// list from here, so a new tool needs no change there.
type ToolInfo struct {
	Name     string `json:"name"`
	Summary  string `json:"summary"`
	Approval string `json:"approval"`
}

func (agent *Agent) ToolsEvent() Event {
	event := Event{Type: "tools"}

	for _, tool := range tools {
		event.BuiltInTools = append(event.BuiltInTools, ToolInfo{Name: tool.Name, Summary: tool.Summary, Approval: tool.Approval})
	}

	if disabled := agent.disabledTools.Load(); disabled != nil {
		event.DisabledTools = *disabled
	}

	return event
}

// availableTools are the schemas of the built-in tools the user did not turn
// off, cut down to untrustedToolNames while the folder is not trusted, and
// the MCP servers' tools once it is.
func (agent *Agent) availableTools() []json.RawMessage {
	var schemas []json.RawMessage

	for _, tool := range tools {
		if !agent.isToolAllowed(tool.Name) {
			continue
		}

		if tool.Name == switchToolName {
			schemas = append(schemas, switchSchema(agent.profile))
		} else {
			schemas = append(schemas, tool.Schema)
		}
	}

	if !agent.isTrusted {
		return schemas
	}

	return append(schemas, mcpServers.Schemas()...)
}

// isToolAllowed checks a call against the folder's trust and the tools the
// user turned off, in case the model calls a tool it was not offered.
func (agent *Agent) isToolAllowed(name string) bool {
	if agent.isToolDisabled(name) {
		return false
	}

	return agent.isTrusted || slices.Contains(untrustedToolNames, name)
}

// needsApproval reports whether the user is asked before the call runs.
// Reading is free inside the project; outside it, where keys and tokens
// live, the user is asked first, so that text the model read cannot send it
// off to collect them unseen.
func needsApproval(directory string, call ToolCall) bool {
	if call.Name == "focus__read" || call.Name == "focus__list" || call.Name == "focus__search" {
		return !readsInsideProject(directory, callPath(call))
	}

	if tool := findTool(call.Name); tool != nil {
		return tool.NeedsApproval
	}

	return mcpServers.NeedsApproval(call.Name)
}

// readsInsideProject reports whether a read call's path, from callPath, is
// in the project. A path through a link is refused before this, so it is
// where the call reads. A call it cannot make sense of is not.
func readsInsideProject(directory, path string) bool {
	resolvedPath, err := resolvePath(directory, path)

	return err == nil && isInside(resolvedPath, directory)
}

// pathRefusal is why a file tool's call is refused before the user is asked,
// or empty: a path through a link, into .focus, or out of reach of the tool.
// In a folder the user has not trusted, looking stays inside the project.
func pathRefusal(directory string, isTrusted bool, call ToolCall) string {
	var arguments struct {
		Path string `json:"path"`
		From string `json:"from"`
		To   string `json:"to"`
	}

	if json.Unmarshal([]byte(call.Arguments), &arguments) != nil {
		return ""
	}

	var err error

	switch call.Name {
	case "focus__read", "focus__list", "focus__search":
		path := callPath(call)
		_, err = resolveLookingPath(directory, path)

		if err == nil && !isTrusted && !readsInsideProject(directory, path) {
			err = fmt.Errorf("%s is outside the project, and this folder is not trusted yet, so only its own files can be looked at. Look inside the project, or tell the user they can trust the folder.", path)
		}

	case "focus__edit", "focus__write":
		_, err = resolveWritablePath(directory, arguments.Path)

	case "focus__delete":
		_, err = resolveEntryPath(directory, arguments.Path)

	case "focus__move":
		if _, err = resolveEntryPath(directory, arguments.From); err == nil {
			_, err = resolveEntryPath(directory, arguments.To)
		}
	}

	if err != nil {
		return "Error: " + err.Error()
	}

	return ""
}

// callPath is the path a call's arguments name, as the tool reads it:
// focus__list and focus__search without one look at the project root.
// Arguments that are not valid JSON name none.
func callPath(call ToolCall) string {
	var arguments struct {
		Path string `json:"path"`
	}

	if json.Unmarshal([]byte(call.Arguments), &arguments) != nil {
		return ""
	}

	if arguments.Path == "" && (call.Name == "focus__list" || call.Name == "focus__search") {
		return "."
	}

	return arguments.Path
}

// isKnownTool reports whether a built-in tool or a connected MCP server's
// tool has this name.
func isKnownTool(name string) bool {
	if findTool(name) != nil {
		return true
	}

	_, _, found := mcpServers.findTool(name)

	return found
}

func findTool(name string) *Tool {
	for position := range tools {
		if tools[position].Name == name {
			return &tools[position]
		}
	}

	return nil
}

// runTool always returns text for the model. A failure becomes the result,
// worded so the model can correct itself, instead of ending the turn.
func runTool(ctx context.Context, directory string, call ToolCall) string {
	var result string
	var err error

	if tool := findTool(call.Name); tool != nil {
		result, err = tool.Run(ctx, directory, json.RawMessage(call.Arguments))
	} else if _, _, found := mcpServers.findTool(call.Name); found {
		result, err = mcpServers.Call(ctx, call.Name, json.RawMessage(call.Arguments))
	} else {
		// An MCP server stopped after the call was checked;
		// agent.unknownToolResult answers the other unknown names.
		return fmt.Sprintf("Error: there is no tool %q. Use only the tools you are offered.", call.Name)
	}

	if err != nil {
		result = "Error: " + err.Error()
	}

	output := cappedBuffer{limit: outputLimit()}

	// A skill is cut to its own size when loaded, so a lower output limit
	// does not cut it short.
	if call.Name == "focus__skill" {
		output.limit = max(output.limit, skillOutputBytes)
	}

	output.Write([]byte(result))

	return output.String()
}

func decodeArguments(rawArguments json.RawMessage, target any) error {
	if err := json.Unmarshal(rawArguments, target); err != nil {
		return fmt.Errorf("the arguments are not valid JSON for this tool (%v). Call the tool again with the documented parameters.", err)
	}

	return nil
}

func resolvePath(directory, path string) (string, error) {
	if path == "" {
		return "", errors.New("path is required.")
	}

	// Cleaned as filepath.Join cleans a relative one: the checks clean a
	// path, so the tools must use the same path. Raw, /project/link/../x
	// would pass as /project/x while the system writes beside where the
	// link leads.
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}

	return filepath.Join(directory, path), nil
}

// outputNoteRoom is the part of the output limit kept for the note a tool
// adds after its output, such as a command's exit code.
const outputNoteRoom = 200

// cappedBuffer keeps the first and last halves of its limit, the output
// limit unless set, and counts what it dropped in between, so a runaway
// command cannot fill memory or the model's context.
type cappedBuffer struct {
	head       []byte
	tail       []byte
	totalBytes int
	limit      int
}

func (buffer *cappedBuffer) Write(data []byte) (int, error) {
	writtenBytes := len(data)
	buffer.totalBytes += writtenBytes

	if buffer.limit == 0 {
		buffer.limit = outputLimit()
	}

	halfSize := buffer.limit / 2

	if headRoom := halfSize - len(buffer.head); headRoom > 0 {
		headBytes := min(headRoom, len(data))
		buffer.head = append(buffer.head, data[:headBytes]...)
		data = data[headBytes:]
	}

	buffer.tail = append(buffer.tail, data...)

	if excessBytes := len(buffer.tail) - halfSize; excessBytes > 0 {
		buffer.tail = append(buffer.tail[:0], buffer.tail[excessBytes:]...)
	}

	return writtenBytes, nil
}

func (buffer *cappedBuffer) String() string {
	omittedBytes := buffer.totalBytes - len(buffer.head) - len(buffer.tail)

	if omittedBytes == 0 {
		return string(buffer.head) + string(buffer.tail)
	}

	return fmt.Sprintf("%s\n[... %d bytes omitted ...]\n%s", buffer.head, omittedBytes, buffer.tail)
}

func runShell(ctx context.Context, directory string, rawArguments json.RawMessage) (string, error) {
	var arguments struct {
		Command string `json:"command"`
	}

	if err := decodeArguments(rawArguments, &arguments); err != nil {
		return "", err
	}

	if strings.TrimSpace(arguments.Command) == "" {
		return "", errors.New("command is required.")
	}

	return runCommand(ctx, directory, arguments.Command, shellTimeout())
}

func runCommand(ctx context.Context, directory, command string, timeout time.Duration) (string, error) {
	timeoutCtx, cancelTimeout := context.WithTimeout(ctx, timeout)
	defer cancelTimeout()

	// Room for the note added below, so the result's own cap does not cut
	// again and replace this count of what was left out with a small one.
	output := cappedBuffer{limit: outputLimit() - outputNoteRoom}
	process := shellProcess(timeoutCtx, directory, command)
	process.Stdout = &output
	process.Stderr = &output

	// A background child can keep the output pipe open after the shell
	// exits; do not wait for it.
	process.WaitDelay = time.Second

	err := process.Run()

	// What the command left running in the background ends with it, as
	// nothing would stop it later. A server meant to keep running belongs
	// to the user's own terminal.
	if process.Process != nil {
		syscall.Kill(-process.Process.Pid, syscall.SIGKILL)
	}

	result := output.String()
	var exitError *exec.ExitError

	switch {
	case ctx.Err() != nil:
		result += "\n[stopped by the user]"

	case timeoutCtx.Err() != nil:
		result += fmt.Sprintf("\n[killed: no result after %s. Run a narrower or faster command.]", timeout)

	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		if result == "" {
			result = "[no output]"
		}

	case errors.As(err, &exitError):
		result += fmt.Sprintf("\n[exit code %d]", exitError.ExitCode())

	default:
		return "", fmt.Errorf("the command could not be started (%v). Check that its program is installed, with which.", err)
	}

	return strings.TrimPrefix(result, "\n"), nil
}

// firstShownLine is where focus__read and focus__fetch start showing a file
// or page: the offset asked for, counted from 1, unless it is past the end.
func firstShownLine(offset, lineCount int, what string) (int, error) {
	firstLine := max(offset, 1)

	if firstLine > lineCount {
		return 0, fmt.Errorf("offset %d is past the end of the %s, which has %d lines. Use a smaller offset.", firstLine, what, lineCount)
	}

	return firstLine, nil
}

// schemaToolName is the name a tool's schema gives it, or empty.
func schemaToolName(schema json.RawMessage) string {
	var tool struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}

	json.Unmarshal(schema, &tool)

	return tool.Function.Name
}

// writeLines writes lines from firstLine on, counted from one, as
// formatLine shows them: at most lineLimit, and whole lines only, leaving
// room for the closing note, so the shared output cap never cuts the middle
// out of a file or page. At least one line is written. When lines are left,
// a note says how to read on with toolName.
func writeLines(output *strings.Builder, lines []string, firstLine, lineLimit int, toolName string, formatLine func(number int, line string) string) {
	byteBudget := outputLimit() - outputNoteRoom
	lastLine := firstLine - 1

	for lastLine < len(lines) && lastLine-firstLine+1 < lineLimit {
		shownLine := formatLine(lastLine+1, lines[lastLine])

		if lastLine >= firstLine && output.Len()+len(shownLine) > byteBudget {
			break
		}

		output.WriteString(shownLine)
		lastLine++
	}

	if lastLine < len(lines) {
		fmt.Fprintf(output, "[showing lines %d-%d of %d. To continue, %s with offset %d.", firstLine, lastLine, len(lines), toolName, lastLine+1)

		// Paging through a long file fills the context; a search finds
		// the part the model needs.
		if toolName == "focus__read" {
			output.WriteString(" Or find the part you need with focus__search, and read around it with offset and limit.")
		}

		output.WriteString("]")
	}
}
