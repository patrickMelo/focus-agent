package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	tools "github.com/patrickMelo/focus-tools/package"
)

// The built-in tools are moving to the shared tools library one by one. A
// tool whose Command is set runs through builtinRunner, which checks and
// repairs its arguments and pages its result; the others still run their
// own Run. The library names a command "list" where the model knows
// focus__list, so the prefix is taken off going in and put back on in
// what the model reads.

// builtinRunner runs the built-in tools that are commands of the library.
var builtinRunner = &tools.Runner{Commands: tools.NewSet(builtinCommands()...)}

// builtinCommands are the commands of builtinTools, in their order.
func builtinCommands() []tools.Command {
	var commands []tools.Command

	for _, tool := range builtinTools {
		if tool.Command != nil {
			commands = append(commands, *tool.Command)
		}
	}

	return commands
}

const builtInPrefix = builtInNamespace + mcpToolSeparator

func commandName(toolName string) string {
	return strings.TrimPrefix(toolName, builtInPrefix)
}

// commandSchema is a command's schema as llama.cpp takes a tool. The
// library writes only the arguments, short and always the same; the fields
// here are in a fixed order too, as a changed schema makes the model server
// read the whole conversation again.
func commandSchema(command tools.Command) json.RawMessage {
	type function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	}

	schema, err := json.Marshal(struct {
		Type     string   `json:"type"`
		Function function `json:"function"`
	}{"function", function{builtInPrefix + command.Name, command.Description, command.Schema()}})

	// A schema the library wrote always encodes, so this is a mistake in
	// the program, which its first start shows.
	if err != nil {
		panic(err)
	}

	return schema
}

// toolSchema is what the model is offered of a built-in tool.
func toolSchema(tool *Tool) json.RawMessage {
	if tool.Command != nil {
		return commandSchema(*tool.Command)
	}

	return tool.Schema
}

// commandCaller is who calls a command: offered names it to the model by
// the names it was offered.
func commandCaller(offered func(name string) bool) tools.Caller {
	return tools.Caller{
		Limit: outputLimit(),
		Reader: tools.Reader{Name: func(command string) (string, bool) {
			name := builtInPrefix + command

			return name, offered(name)
		}},
	}
}

func (agent *Agent) commandCaller(parent string) tools.Caller {
	offered := agent.offeredToolNames(parent)
	caller := commandCaller(func(name string) bool { return slices.Contains(offered, name) })
	caller.Conversation = agent.conversation(parent)

	return caller
}

// conversation is what the library knows of one conversation: the main one,
// or a subagent's by its call. It refuses repeated calls of the commands,
// keeps their results to read on from, and knows the files the model saw.
// Focus's own call log does the same for the tools outside the library,
// and noteCall tells the conversation when one of them may have changed
// something.
func (agent *Agent) conversation(parent string) *tools.Conversation {
	if agent.conversations == nil {
		agent.conversations = map[string]*tools.Conversation{}
	}

	conversation := agent.conversations[parent]

	if conversation == nil {
		conversation = tools.NewConversation(true)
		agent.conversations[parent] = conversation
	}

	return conversation
}

// startConversations begins a turn: the user said something new, so the
// main conversation may repeat calls again, and the subagents of earlier
// turns are over.
func (agent *Agent) startConversations() {
	main := agent.conversations[""]
	main.NewTurn()
	agent.conversations = nil

	if main != nil {
		agent.conversations = map[string]*tools.Conversation{"": main}
	}
}

// commandCall prepares a call to a built-in command again, for what it
// tells before it runs, such as its subjects. The call was checked before,
// and preparing the same arguments again gives the same call. It is false
// for a tool outside the library, and for arguments that do not check.
func commandCall(call ToolCall) (tools.Call, bool) {
	if !isRunByLibrary(call.Name) {
		return tools.Call{}, false
	}

	prepared, err := builtinRunner.Prepare(commandName(call.Name), json.RawMessage(call.Arguments))

	return prepared, err == nil
}

// commandSubjects is what a call to a built-in command acts on, for the
// allow rules: paths made absolute, and other subjects as they are. A call
// whose subjects cannot be told has none, so that no pattern matches it.
func commandSubjects(directory string, prepared tools.Call) (subjects []string, isPath bool) {
	if prepared.Subjects.Unknown {
		return nil, false
	}

	isPath = len(prepared.Subjects.List) > 0

	for _, subject := range prepared.Subjects.List {
		if subject.Kind == "path" {
			subjects = append(subjects, realPath(directory, subject.Value))
		} else {
			subjects = append(subjects, subject.Value)
			isPath = false
		}
	}

	return subjects, isPath
}

// pathSubjects are the paths a call names, as the model wrote them.
func pathSubjects(prepared tools.Call) []string {
	var paths []string

	for _, subject := range prepared.Subjects.List {
		if subject.Kind == "path" {
			paths = append(paths, subject.Value)
		}
	}

	return paths
}

// isLocalLook reports whether a command only reads on this machine, which
// needs no approval inside the project.
func isLocalLook(command tools.Command) bool {
	return command.Effect == tools.Reads && command.Local
}

// isRunByLibrary reports whether a built-in tool runs through builtinRunner.
func isRunByLibrary(toolName string) bool {
	tool := findTool(toolName)

	return tool != nil && tool.Command != nil
}

// prepareCommand checks a call to a built-in command and makes its
// arguments exact, as they will be shown, approved and run. A refusal is
// the text for the model.
func prepareCommand(call ToolCall, caller tools.Caller) (tools.Call, string) {
	prepared, err := builtinRunner.Prepare(commandName(call.Name), json.RawMessage(call.Arguments))

	if err != nil {
		return tools.Call{}, problemText(err, caller)
	}

	return prepared, ""
}

// problemText writes an error from the library for the model, with the
// names it knows the tools by.
func problemText(err error, caller tools.Caller) string {
	if problem, isProblem := err.(*tools.Problem); isProblem {
		return "Error: " + caller.Reader.Problem(problem)
	}

	return "Error: " + err.Error()
}

// problemOf is an error of Focus's own for the runner. Focus's errors
// already say what to do differently, so the runner must not add its own
// general advice.
func problemOf(err error) error {
	if _, isProblem := err.(*tools.Problem); isProblem {
		return err
	}

	return &tools.Problem{What: err.Error()}
}

type projectKey struct{}

// runBuiltinCommand runs a prepared call in the project. A command takes only its
// arguments, so the project directory comes with the context.
func runBuiltinCommand(ctx context.Context, directory string, call tools.Call, caller tools.Caller) tools.Output {
	// A skill is shown at its own size, so that a low output limit does not
	// cut instructions the model has to follow into many parts.
	if call.Command.Name == skillCommand.Name {
		caller.Limit = max(caller.Limit, skillOutputBytes)
	}

	// The command time limit is a setting, which may change while Focus
	// runs.
	if call.Command.Name == shellCommand.Name {
		call.Command.Timeout = shellTimeout()
	}

	return builtinRunner.Run(context.WithValue(ctx, projectKey{}, directory), call, caller)
}

// checkBuiltinCommand says whether the runner would refuse a call, before
// the user is asked about it: the command's own checks, such as a change to
// a file the model has not read, and a repeat of a call already answered.
// The runner counts a refusal, so a model that keeps trying is told so. Run
// checks again, as the file may change while the user decides.
func checkBuiltinCommand(ctx context.Context, directory string, call tools.Call, caller tools.Caller) error {
	return builtinRunner.Check(context.WithValue(ctx, projectKey{}, directory), call, caller)
}

// projectDirectory is the directory of the project a command runs in. A
// command run outside Focus's agent, as tools.Check runs it, is in the
// working directory.
func projectDirectory(ctx context.Context) string {
	if directory, isSet := ctx.Value(projectKey{}).(string); isSet {
		return directory
	}

	directory, _ := os.Getwd()

	return directory
}

// countOf writes a count with its noun, such as "1 file" or "3 files".
func countOf(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}

	switch {
	case strings.HasSuffix(noun, "ch"), strings.HasSuffix(noun, "sh"), strings.HasSuffix(noun, "s"):
		return fmt.Sprintf("%d %ses", count, noun)
	case strings.HasSuffix(noun, "file or folder"):
		return fmt.Sprintf("%d files or folders", count)
	}

	return fmt.Sprintf("%d %ss", count, noun)
}

// callView is what the page shows of a built-in command's call before its
// result: the line of its card and what the person approving it reads. It
// is nil for any other tool, and for arguments the command refuses. A saved
// call is described again from its arguments, so records need not keep it.
func callView(call ToolCall) *tools.Description {
	prepared, isCommand := commandCall(call)

	if !isCommand {
		return nil
	}

	return &prepared.Description
}
