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

	tools "github.com/patrickMelo/focus-tools/package"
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

	// Command is set for a tool that has moved to the tools library, which
	// then gives its schema and runs it in place of Schema and Run.
	Command *tools.Command
}

// builtinTools are the built-in tools, each defined beside its code: focus__shell
// here, the file tools in files.go, the web tools in web.go, focus__skill
// in skills.go and focus__subagent in subagent.go. They are in the order the
// model has always seen them, as a new order would make its server read
// the whole conversation again.
var builtinTools = []Tool{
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
	readRestTool,
}

// readRestTool is the library's read_rest, which reads on in a long result
// of a command that cannot page itself. It is last, as it came last: a new
// tool anywhere else would make the model server read the whole
// conversation again.
var readRestTool = Tool{
	Summary:  "Reads on in a long result of another tool.",
	Approval: "Runs without asking.",
	Name:     "focus__read_rest",
}

// The runner offers read_rest among its commands; builtinRunner is made
// from builtinTools, so the tool gets its command after both are made.
func init() {
	command, err := builtinRunner.Offered().Find("read_rest")

	if err != nil {
		panic(err)
	}

	findTool(readRestTool.Name).Command = &command
}

var shellTool = Tool{
	Summary:       "Runs a command with your own rights.",
	Approval:      "Asks first.",
	Name:          "focus__shell",
	NeedsApproval: true,
	Command:       &shellCommand,
}

type shellArguments struct {
	Command string `json:"command" min:"1" help:"For example: go test ./..."`
}

// A command can do anything the user can, also remove what cannot be
// brought back, and reach other machines.
var shellCommand = tools.New(tools.Definition[shellArguments]{
	Name:        "shell",
	Description: "Run a shell command in the project directory, to build, run tests or use git. Look at files with focus__list and focus__search instead. Each command starts in the project directory: cd and variables do not carry over to the next. Commands cannot read input, so pass flags such as -y. The command runs with the user's own rights.",
	Effect:      tools.Destroys,
	Describe:    describeShell,
	Subjects:    shellSubjects,
	Run:         runShell,
})

// describeShell shows the whole command below the line of an open card,
// where a long one is not cut short, so the page hides it on the line.
func describeShell(arguments shellArguments) tools.Description {
	return tools.Description{
		Summary: arguments.Command,
		Preview: []tools.Block{{Kind: tools.TextBlock, Text: arguments.Command}},
	}
}

// shellSubjects is the command itself, for the allow rules. One made of
// several, such as a; b or a | b, cannot be told apart from what it does,
// so no rule may allow it.
func shellSubjects(arguments shellArguments) tools.Subjects {
	command := strings.TrimSpace(arguments.Command)

	for _, mark := range compoundShellMarks {
		if strings.Contains(command, mark) {
			return tools.Subjects{Unknown: true}
		}
	}

	return tools.Subjects{List: []tools.Subject{{Kind: "command", Value: command}}}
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
var untrustedToolNames = []string{"focus__read", "focus__list", "focus__search", "focus__read_rest"}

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

	for _, tool := range builtinTools {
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

	for _, tool := range builtinTools {
		if !agent.isToolAllowed(tool.Name) {
			continue
		}

		if tool.Name == switchToolName {
			schemas = append(schemas, switchSchema(agent.profile))
		} else {
			schemas = append(schemas, toolSchema(&tool))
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
	if prepared, isCommand := commandCall(call); isCommand && isLocalLook(prepared.Command) {
		return slices.ContainsFunc(pathSubjects(prepared), func(path string) bool { return !readsInsideProject(directory, path) })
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

	// A command that looks at files may only look where the folder's trust
	// lets it.
	if prepared, isCommand := commandCall(call); isCommand && isLocalLook(prepared.Command) {
		for _, path := range pathSubjects(prepared) {
			if _, err = resolveLookingPath(directory, path); err != nil {
				break
			}

			if !isTrusted && !readsInsideProject(directory, path) {
				err = fmt.Errorf("%s is outside the project, and this folder is not trusted yet, so only its own files can be looked at. Look inside the project, or tell the user they can trust the folder.", path)
				break
			}
		}
	}

	switch call.Name {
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

// callPath is the path a call's arguments name, for a tool outside the
// library and for an image read. Arguments that are not valid JSON name
// none.
func callPath(call ToolCall) string {
	var arguments struct {
		Path string `json:"path"`
	}

	if json.Unmarshal([]byte(call.Arguments), &arguments) != nil {
		return ""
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
	for position := range builtinTools {
		if builtinTools[position].Name == name {
			return &builtinTools[position]
		}
	}

	return nil
}

// runTool always returns text for the model. A failure becomes the result,
// worded so the model can correct itself, instead of ending the turn.
func runTool(ctx context.Context, directory string, call ToolCall) string {
	var result string
	var err error

	if tool := findTool(call.Name); tool != nil && tool.Command != nil {
		caller := commandCaller(func(string) bool { return true })
		prepared, refusal := prepareCommand(call, caller)

		if refusal != "" {
			return refusal
		}

		return runBuiltinCommand(ctx, directory, prepared, caller).Text
	} else if tool != nil {
		result, err = tool.Run(ctx, directory, json.RawMessage(call.Arguments))
	} else if _, _, found := mcpServers.findTool(call.Name); found {
		result, err = mcpServers.Call(ctx, call.Name, json.RawMessage(call.Arguments))
	} else {
		// An MCP server stopped after the call was checked;
		// agent.unknownToolResult answers the other unknown names.
		return fmt.Sprintf("Error: there is no tool %q. Use only the tools you are offered.", call.Name)
	}

	// A tool outside the library may still return one of its problems,
	// whose steps must name the tools as the model knows them.
	if err != nil {
		result = problemText(err, commandCaller(func(string) bool { return true }))
	}

	output := cappedBuffer{limit: outputLimit()}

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

// cappedBuffer caps the tools outside the library, MCP tools among them.
// It keeps the first and last halves of its limit, the output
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

// shellName is the shell commands run in: bash when the machine has it,
// since models write bash, and sh otherwise.
func shellName() string {
	if _, err := exec.LookPath("bash"); err == nil {
		return "bash"
	}

	return "sh"
}

// runShell runs the command in the user's shell. What it started is
// stopped with it, as nothing would stop it later: a server meant to keep
// running belongs to the user's own terminal.
func runShell(ctx context.Context, arguments shellArguments) (tools.Result, error) {
	program := tools.Program{Name: shellName(), Arguments: []string{"-c", arguments.Command}, Folder: projectDirectory(ctx)}
	ended, err := program.Run(ctx)

	if err != nil && ctx.Err() == nil {
		return tools.Result{}, &tools.Problem{What: fmt.Sprintf("the command could not be started (%v)", err), Next: "Check that its program is installed, with which"}
	}

	result := ended.Result()

	if len(result.Blocks) == 0 && ended.ExitCode == 0 {
		result.Text = "The command printed nothing."
	}

	return result, err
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
