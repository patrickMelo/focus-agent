---
name: add-tool
description: Adds or changes a built-in tool of Focus, such as focus__shell, focus__read or focus__fetch. Use when: give the model a new tool, or change what a tool takes or returns.
---

A built-in tool touches the Go code, the page, the prompts, README.md and the tests. Do the steps in order. Read each file before you edit it.

## 1. The tool: source/tools.go and its own file

1. **Name it** `focus__` plus a short verb or noun, such as `focus__read`. Two underscores part the namespace from the name, as for MCP tools.
2. **Define it** as a `Tool` variable next to its code, in the file of its kind: the file tools in `source/files.go`, the web tools in `source/web.go`. A large tool gets a file of its own.
3. **Add it to the end** of the `tools` list in `source/tools.go`. Never reorder that list: the model server would read the whole conversation again.
4. **Fill in the fields:**
   - `Name`, and `Schema`: the OpenAI function format as a raw JSON string. Write the descriptions for a small model: short, concrete, with an example value.
   - `Summary` (what it does) and `Approval` (whether it asks first): the Tools page shows them.
   - `Run`: `func(ctx context.Context, directory string, rawArguments json.RawMessage) (string, error)`.
   - `NeedsApproval: true` if the tool changes anything, sends anything out of the machine, or reads outside the project. If the answer depends on the arguments, as for `focus__read`, decide it in `needsApproval` in `source/tools.go`.
5. **Write `Run`:**
   - Decode the arguments with `decodeArguments`.
   - Return an `error` worded so the model can fix its next call. `runTool` turns it into an `Error: …` result.
   - A path the tool reads: resolve it with `resolveLookingPath`. A path it writes, moves or deletes: resolve it with `resolveWritablePath`.
   - Run commands only through `runCommand`, or `programProcess` for a program that keeps running, so that Stop and the time limit end them.
   - Cap the result at `outputLimit()`. Stop at a whole line and say how to get the rest, as `runRead` does with its `[showing lines …]` note.
   - Stop when `ctx` is cancelled: the user's Stop cancels it.

## 2. The page: source/web/app.js

1. In `summarizeToolCall`, return the one argument worth showing in the card's title line.
2. In `describeToolCall`, show the arguments in the card's body if they are worth reading.
3. In `resultStatus`, mark a result that means failure (`failed`) or a partial answer (`partial`) when the `Error:` prefix is not enough.

## 3. The prompts: source/prompts/

Build's prompt is `prompt.md`, Research's is `research.md`. Add a rule only if the model must know when to prefer this tool over another, in the prompt of each profile that offers it. A prompt change makes the model server read the whole conversation again once.

## 4. README.md

Add the tool to the "Tools" line under "Features" if a user would look for it.

## 5. Tests: source/tools_test.go

1. Call the tool as the model would: `callTool(test, directory, "focus__name", map[string]any{…})`.
2. Cover the normal result, each error the model can cause, and the cap on long output.
3. `TestToolsHavePageTexts` checks `Summary` and `Approval`.
4. If the tool checks paths or approval, run the fuzz target for it, as AGENTS.md says.
5. Run the go-check skill.

Done when: the tool works in its tests, the Tools page lists it, and go-check is clean.
