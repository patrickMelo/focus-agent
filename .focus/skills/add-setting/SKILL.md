---
name: add-setting
description: Adds a setting to Focus, or changes how one is stored. Use when: a feature needs something the user can choose, switch on or off, or configure.
---

Two rules hold for every setting:

- **It is saved in `.focus/config.json`.** Never only in the browser (`localStorage`) or only in memory, so the next start of Focus picks up where the last one ended.
- **It can be changed on the page.** The config file is where it lives, not the only way to change it.

Do the steps in order. Read each file before you edit it. `handleLimits` in `source/limits.go` is a good model to copy.

## 1. The config: source/main.go

1. **Add a field** with a `json` tag to `Config`. A setting with several parts gets a struct of its own, as `Appearance` and `LimitsConfig` do.
2. **Give it its default** in `loadConfig`, before the file is read, so a key the file leaves out keeps the default.
3. **Check its values** in a `check() error` method, as `LimitsConfig.check` does. At start-up, fall back to the default for a value that fails the check.
4. **The app keeps it** in `app.config`, under `app.mutex`. Both profiles share every setting: one the agent uses goes to both agents through `app.eachAgent`.

## 2. Saving it and telling the pages

1. **Add a `POST` handler:**
   - Decode the body. If it does not decode, answer `http.StatusBadRequest` with what is required.
   - Run the check. If it fails, answer `http.StatusBadRequest` with its error.
   - Call `app.saveSetting(response, "key", value, Event{…}, apply)`. It writes the key with `saveConfigKey`, which keeps every other key of the file, runs `apply` under `app.mutex`, and sends the event to every page.
   - In `apply`, set `app.config` and hand the value to the code that uses it.
2. **Add an `Event` field** for the value in `source/agent.go`, a pointer with `omitempty`.
3. **Add the event to `settingEvents`** in `source/main.go`. Every page reads those first: at start-up, and after Archive, Wipe or Rewind.
4. **Register the route** in `run`, beside the other `POST` routes.
5. **Apply it at start-up** in `run` too, if the agent uses it.
6. **Decide about a running turn.** If the setting changes what the model is sent, decide whether it may change during a turn; `handleMCPServers` refuses to.

## 3. The page: source/web/

1. **Pick the place.** Put the control on the Settings page it fits (Model, General, Tools, MCP, Approvals and the rest). Put it in a status-bar popup, such as appearance, only if it is about the view.
2. **Build it** with the helpers in `app.js`: `createField`, `createTextInput`, `createNumberInput`, `createCheckbox`, `createSaveBar`.
3. **Save it** with `postOrShowProblem`, which shows a refusal in the page's panel.
4. **Show it from the event**, in `handleEvent`, not from the click, so every page shows the same value. A field the user is still editing keeps what they typed, as `showSavedFields` does.

## 4. README.md

Change README.md only if the setting is a feature a user would look for.

## 5. Tests

1. Test loading the default, loading a saved value, refusing an invalid value, and keeping unknown keys when saving. `TestSaveAppearance` in `source/session_test.go` and `TestLimitsConfig` in `source/limits_test.go` are models.
2. Run the go-check skill.

Done when: the setting is saved, shown on every page, and its tests and go-check pass.
