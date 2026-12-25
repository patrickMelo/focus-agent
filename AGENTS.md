# Focus

Focus is a minimal local coding agent. It is one Go program in `source/` (a flat `package main`) that talks to a llama.cpp model server, plus a web page in `source/web/` that is built into the program. README.md is the short public overview. The code and its comments hold the details.

## Commands

Run every command from the project root.

- Build: `go build -o focus ./source`
- Test: `go test ./source`
- Format: `gofmt -l source` lists unformatted files; fix them with `gofmt -w <file>`.
- Vet: `go vet ./source`
- Check the page: `node --check source/web/app.js`, and the same for any other `.js` file you changed.
- Fuzz one target: `go test ./source -run '^$' -fuzz '^FuzzShellRule$' -fuzztime 1m`. The targets are in `source/fuzz_test.go`. Run one target at a time.

The go-check skill runs format, vet, test and build.

## Before you say a change is done

1. Run format, vet, test and build. Fix what they report.
2. If you changed `source/web/`, run `node --check` on each changed `.js` file.
3. If you changed approval rules, path checks or a parser, run the fuzz target for it. A fuzzer saves the input that broke the code under `source/testdata/fuzz/`; keep that file.
4. If you changed something a user would look for, add one line to the feature list in README.md.

## Rules

- **Ask first for a new feature or a change in behaviour.** Describe the design and wait for the user's yes. Do small, explicit requests directly.
- **No new dependencies** without asking. The page has no framework and no build step.
- **Every setting is saved in `.focus/config.json` and can be changed on the page.** Never keep a setting only in the browser or only in memory. See the add-setting skill.
- **The page never turns text into markup.** Build elements with `createElement` and `textContent`. Never use `innerHTML`.
- **Commit or push only when the user asks.** Write the message with the commit-message skill.
- **Never commit `.focus/config.json`, sessions, the archive or images.** They can hold personal data; `.focus/.gitignore` keeps them out. Only `.focus/skills/` and `.focus/.gitignore` are committed.
- **Keep README.md short:** what Focus is, a feature list, and how to build and run it.

## Safety in the code

Commands run with the user's own rights; there is no sandbox. Folder trust and approvals keep the user safe, so keep these true:

- Start commands and MCP servers only through the library's `tools.Program`. It runs them in a process group of their own, which Stop ends with everything they started.
- A tool that changes or sends something sets `NeedsApproval: true`. An allow rule can let it run without asking. A change to AGENTS.md always asks (`changesInstructions`).
- A tool that writes, moves or deletes resolves its path with `resolveWritablePath`. It keeps the tool inside the project and out of `.focus` and the hooks and config of every `.git`.
- A tool that reads, lists or searches resolves its path with `resolveLookingPath`. It keeps the tool out of `.focus`, except `.focus/skills`.
- The file tools never follow a symbolic link: both resolvers refuse a path through one. The only link Focus follows is the project folder's own path, resolved once at start.
- In an untrusted folder, read, list and search are refused outside the project (`pathRefusal`).

## Locks and turns

- Take locks in this order only: `App.mcpMutex`, then `App.mutex`, then `Agent.mutex`. Code that holds one lock never takes a lock earlier in that list.
- Agent callbacks, such as `App.emitFrom`, take no lock.
- The app owns a turn: it marks the turn running, and after the agent returns it clears that and sends `done`.
- `App.agent` is the active profile's agent. A profile switch changes it during a turn, so code outside the turn reads it under `App.mutex`.

## Code style

- Use descriptive names: no `a`, `b`, `x` or a bare `index`.
- Put an empty line between blocks of logic, in Go and JavaScript.
- Comments say why, not what.
- An error returned to the model says what to do differently.
- A list in Settings shows each item on one line. Anything more (a description, a command, an error) is a hover hint, set with `setHint`. Buttons keep plain tooltips.
- Page buttons have Title Case labels ("Review and Trust") and are pills. The base `button` rule rounds them, so no button sets its own corners. Only menu items (`.menu-item`) are square.
- Buttons that delete or forget something (Forget, Delete, Wipe) are red.

## Trying a running Focus

Never start Focus on port 7878. The developer's own Focus runs there, maybe the one you are talking through.

1. Make a temporary folder with `.focus/config.json` holding `{"listen": "127.0.0.1:7879"}`.
2. Build Focus, then start it in that folder. It prints a link.
3. Every request needs the cookie that link sets. Open the link in a browser, or send `-b focus_7879=<token>` with curl, taking the token from the link.
4. The folder starts untrusted: the model has only `focus__read`, `focus__list` and `focus__search`. To test more, trust it with the banner's Review button, or `POST /trust`.

## Where things are

All Go files are in `source/`.

- `main.go`: the config, the HTTP endpoints, and the hub that sends events to the pages.
- `access.go`: the cookie every request needs, since any process on the machine can open the port.
- `modelstatus.go`: whether the model server is up, and its details for the page.
- `run.go`: the run engine that turns and subagents share. A reply that only looks like an answer gets one more round.
- `agent.go`: the agent and its turn.
- `llm.go`: the model server client.
- `compact.go`: context compaction.
- `subagent.go`: subagents. Records with a `parent` belong to a subagent and never reach the main model.
- `profile.go`: the Build and Research profiles, each with its own session and system prompt; every setting is shared. Also `focus__switch`, which carries a brief or findings to the other profile. One turn runs at a time across both.
- `tools.go`: the list of built-in tools, and `focus__shell`. Each tool is defined next to its code, with the texts the Tools page shows.
- `commands.go`: the runner of the shared tools library (`github.com/patrickMelo/focus-tools`), which runs every built-in tool but `focus__switch` and the subagent tool.
- `files.go`: the file tools, and the page's read-only file viewer.
- `web.go`: `focus__web_search` and `focus__fetch`. `webcache.go`: fetched pages and searches kept in memory for a while.
- `mcp.go`: MCP servers.
- `skills.go`: skills and `focus__skill`.
- `approval.go`: the allow rules for calls that run without asking.
- `checks.go`: catches a small model's usual mistakes before a call is approved, such as a tool under another name, and the same call again and again for the tools outside the library. For a built-in command it runs the library's `Check` there too, which catches the rest: arguments that are not JSON, a repeat, line numbers copied into `focus__edit`, and the edit and write commands' own checks for a file not read and a placeholder for left-out code.
- `images.go`: images pasted or read by `focus__read`, kept in `.focus/images`.
- `instructions.go`: puts AGENTS.md and the skill list in the system prompt, and writes the texts the page edits.
- `session.go`: the sessions, one JSON record per line, and their archive.
- `stats.go`: the session's stats, counted from its records.
- `trust.go`: folder trust and MCP trust.
- `limits.go`: the limits setting, such as model calls per turn, when to compact, and the tools' output limit. A change applies to a running turn from its next round.
- `templates.go`, `templates/skills/`: the skill templates built into the program, which a project copies into `.focus/skills`. They are for any project, so they name no language, tool or folder of this one.
- `prompts/`: the system prompts of Build (`prompt.md`) and Research (`research.md`), and the prompts for compaction and subagents. Changing one makes the model server read the whole conversation again once. `prompts.go` lets a trusted project override each from `.focus/prompts/`.
- `web/`: the page: `index.html`, `app.js`, `markdown.js`, `highlight.js`, `style.css`. See the web-ui skill.

`.focus/` in the project root holds the sessions, the config and the skills. The model's file tools cannot change it, and can read only its skills.
