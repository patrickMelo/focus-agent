---
name: add-event
description: Adds or changes an event that Focus sends from the server to the page, such as progress, a modal to open or a state to show. Use when: the page must learn something new from the server while it runs.
---

Events go one way: the server sends them into the hub, and every page reads them in order. The hub keeps all of a conversation's events and sends them again to a page that connects or reloads. So an event must still make sense when it is read again later.

Do the steps in order. Read each file before you edit it.

## 1. The event: source/agent.go

1. **Reuse `Event`'s fields** when they fit: `Type`, `ID`, `Text`, `Tool`, `Args`, `Parent`, `Time`.
2. **Add a field** only for data that has no home: a pointer to a small struct, with `omitempty`, as `Progress *PromptProgress` is. Its comment names the event types that carry it.
3. **Name the type** in lower case with underscores, after what happened: `approval_request`, `tool_writing`.

## 2. Sending it

1. **The agent sends** with `agent.emit(Event{…})`; the app sends with `app.hub.Emit(Event{…})`.
2. **Only the active profile's agent reaches the pages.** An event the pages need from both profiles, such as a setting, is the app's to send.
3. **Take no lock** inside a callback that sends. Sending takes no lock, so it is safe while holding `App.mutex` or `Agent.mutex`.
4. **Leave `Time` zero.** The hub stamps it. Set it only for an event rebuilt from the session, that stands for something that happened earlier.
5. **Send on a change, not on every token.** A stream callback remembers what it last sent and sends only when that changes.
6. **Send an ending event for every way a thing ends**, Stop and failure included. A reloaded page uses it to close or skip what is over.

## 3. Reading it again

- `Hub.Reset` starts a new list, for Archive, Rewind or a new session. A page then clears itself and reads the list from the start.
- A page must not act on an old event as if it were new. An event that opens a modal or notifies checks whether what it starts has already ended later in the list, or compares `event.time` with now.
- An event that only shows a state, such as a progress bar or a label, can simply be drawn again; the last one wins.

## 4. The page: source/web/app.js

1. **Add a `case`** to the switch in `handleEvent` that calls one function named after what it shows, such as `showApprovalRequest`.
2. **Build elements** with `createElement` and `textContent`. Never use `innerHTML`.
3. **A modal the server waits on**, such as an approval, closes only for its own `id`: another one may already be showing when the answer to the first comes back.
4. **During a turn**, decide whether the activity line under the chat should say what happens.

## 5. Tests

1. In Go, collect the events with the agent's emit callback, `func(event Event) { events = append(events, event) }`. Check their order and content, the ending event included.
2. Run `node --check source/web/app.js`, then the go-check skill.
3. To see it on the page, follow "Trying a running Focus" in AGENTS.md, and reload the page in the middle of the event and after its end.

Done when: the tests check the events and their end, and go-check is clean.
