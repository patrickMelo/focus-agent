---
name: add-tool
description: Adds or changes a built-in tool of Focus, such as focus__shell, focus__read or focus__fetch. Use when: give the model a new tool, or change what a tool takes or returns.
---

A built-in tool touches the Go code, the page, the prompts, README.md and the tests. Do the steps in order. Read each file before you edit it.

## 1. The tool: source/tools.go and its own file

A built-in tool is a command of the shared library `github.com/patrickMelo/focus-tools/package`, imported as `tools`, wrapped in a Focus `Tool`. Read a moved tool first, such as `focus__move` in `source/files.go`.

1. **Name it** `focus__` plus a short verb or noun, such as `focus__read`. Two underscores part the namespace from the name, as for MCP tools. The command's own name is the part after them.
2. **Define it** next to its code, in the file of its kind: the file tools in `source/files.go`, the web tools in `source/web.go`. A large tool gets a file of its own.
3. **Add it to the end** of the `builtinTools` list in `source/tools.go`. Never reorder that list: the model server would read the whole conversation again.
4. **The arguments** are a struct. Its tags make the schema and check the call: `json`, `help` with an example value, `default`, `min`, `max`, `choices`, `kind:"path"` or `kind:"url"`, and `subject:"true"` for what an allow rule names. Embed `tools.Paging` for a tool whose result can be long. Write the help for a small model: short and concrete.
5. **The command** is `tools.New(tools.Definition[Arguments]{Name, Description, Effect, Local, Run})`. `Effect` is `tools.Reads`, `tools.Changes` or `tools.Destroys`; `Local` is true for a tool that stays on this machine.
6. **The `Tool`** has `Name`, `Summary` (what it does) and `Approval` (whether it asks first), which the Tools page shows, and `Command`. Set `NeedsApproval: true` if the tool changes anything or sends anything out of the machine.
7. **Write `Run`:** `func(ctx context.Context, arguments Arguments) (tools.Result, error)`.
   - The project folder is `projectDirectory(ctx)`.
   - A path the tool reads: resolve it with `resolveLookingPath`. A path it writes, moves or deletes: resolve it with `resolveWritablePath`.
   - Return a `*tools.Problem` with `What` and `Next`, and name other tools in `Steps`, so the model can fix its next call.
   - Return the text in `Blocks`. The library pages a long result by the output limit and says how to read on.
   - Run programs only through `tools.Program`, so that Stop and the time limit end them and what they started.
   - Stop when `ctx` is cancelled: the user's Stop cancels it.

## 2. The page: source/web/app.js

The page draws a built-in command's card from what the command says, so it rarely needs a change:

1. The card's line and the approval show the call's `Description`. The library makes one from the arguments: the subjects, or else the first text. Give the command a `Describe` when that says too little, as `focus__search` and `focus__edit` do, with a `Measure` and a `Preview` of blocks.
2. The result shows the `Display`: the outcome picks the dot's colour, `Measure` the right end of the line, and the blocks the body. Return the kind of block that fits, such as `CodeBlock` with `Path`, `OutputBlock` or `MarkdownBlock`.
3. Only a new kind of block needs `createBlock` in `app.js`.

## 3. The prompts: source/prompts/

Build's prompt is `prompt.md`, Research's is `research.md`. Add a rule only if the model must know when to prefer this tool over another, in the prompt of each profile that offers it. A prompt change makes the model server read the whole conversation again once.

## 4. README.md

Add the tool to the "Tools" line under "Features" if a user would look for it.

## 5. Tests: source/tools_test.go

1. Add a sample of the tool to `TestCommands` in `source/commands_test.go`: `tools.Check` tests every command against the library's rules.
2. Call the tool as the model would: `callTool(test, directory, "focus__name", map[string]any{…})`. Cover the normal result and each error the model can cause.
3. `TestToolsHavePageTexts` checks `Summary` and `Approval`.
4. If the tool checks paths or approval, run the fuzz target for it, as AGENTS.md says.
5. Run the go-check skill.

Done when: the tool works in its tests, the Tools page lists it, and go-check is clean.
