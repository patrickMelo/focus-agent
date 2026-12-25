# Focus

A minimal, fully local coding agent: one Go binary and a small web page, talking to your own llama.cpp model server. It reads, searches, edits and runs code in your project, and asks before it changes anything. No cloud, no API keys, no accounts, no telemetry.

Focus is built for one developer on one project at a time. Each project has two conversations, Build and Research, restored on start, and everything (config, session, skills) lives in the project's `.focus` folder, so the agent's setup travels with the code.

![Focus answering two questions about this project, with its tool calls and reasoning folded above each answer](focus.png)

## Features

- **Tools:** shell commands; reading, editing, writing, listing, searching, moving and deleting files; web search and fetch; skills; and subagents.
- **Approvals:** anything that changes or sends something asks first, unless an allow rule you set says otherwise. Commands run with your own rights; there is no sandbox.
- **Folder trust:** a folder that comes with its own `.focus`, such as a cloned repository, starts read-only, inside the project only, until you review and trust it.
- **No symbolic links:** the file tools never follow a link, so a cloned repository cannot point them outside the project.
- **MCP servers:** local commands or remote URLs, with their tools offered to the model.
- **Skills** in the Agent Skills format, with 10 built-in templates: milestone, review (security, bugs, performance, size), plan and spec, refactor and optimise, debug, research, init, onboarding, commit messages and release notes.
- **Subagents** for wide searches and research, each with its own context.
- **Build and Research:** two profiles, each with its own conversation and system prompt. Ask the model to research something first, and it switches to Research with a brief; when you are done, it carries the findings back to Build.
- **AGENTS.md** and the Build, Research, compaction and subagent prompts, all editable on the page.
- **Images:** paste them on the input, or let the model read them from files, with a model that can see.
- **Sessions:** archive the conversation and start afresh, rewind to before any of your messages, or wipe the archive.
- **Compaction:** old tool output is dropped and the conversation summarised as the context fills up, or when you ask; Compact and Archive starts a new session from the summary.
- **Made for small models:** a tool or argument under another name, a wrong path, an edit to a file not read, a placeholder for left-out code, the same call again and again, line numbers copied into an edit, and a tool call written as text or an empty reply are caught and explained; long results come in parts the model reads on; near a turn's limits, the model is asked to answer.
- **The page:** streamed answers and reasoning, markdown with task lists, syntax highlighting, a file viewer that opens paths named in answers, tool results that dim what the model was not shown, and the version of Focus beside its name.
- **Model details** from llama.cpp: the model, its context, slots, reasoning levels and sleep state, with a context meter and prompt read progress.
- **Session stats:** working time without approval waits, turns, model and tool calls, compactions, tokens and average speed.
- **Every setting is on the page**, and saved in `.focus/config.json`.

## Build and run

On Linux, with [Go](https://go.dev) 1.27+ and [llama.cpp](https://github.com/ggml-org/llama.cpp):

```sh
llama-server -hf unsloth/Qwen4-35B-A3B-GGUF:UD-IQ4_XS -c 65536 --jinja --port 8080

git clone <this repository> focus && cd focus
go build -o focus ./source

cd ~/your-project && ~/focus/focus      # then open the link it prints
```

Focus uses the model server at `http://127.0.0.1:8080`. Set another address on the page, or run `focus http://host:port` to use one for a single run. On Windows, run Focus inside WSL2.

## License

[MIT](LICENSE)
