---
name: web-ui
description: Changes the page of Focus in source/web. Use when: any change to index.html, app.js, markdown.js, highlight.js or style.css.
---

The page is plain HTML, CSS and JavaScript, built into the Go program. There is no framework, no build step and no package to install. Keep it that way.

## JavaScript

- **Never turn text into markup.** Build elements with `createElement(tagName, className, text)` and set text with `textContent`. Never use `innerHTML`, `insertAdjacentHTML` or HTML strings: the page shows text from the model, files and web pages. `markdown.js` and `highlight.js` follow the same rule.
- **Reuse the helpers in `app.js`** before you write new ones:
  - Controls: `createButton`, `createSmallButton`, `createCheckbox`, `createField`, `createTextInput`, `createNumberInput`, `createSaveBar`.
  - Hover hints on text: `setHint`.
  - Posting: `postOrShowProblem` on a settings page, `postOrNotify` elsewhere.
  - Popups: `addPopup`, which keeps one popup open at a time.
- **Draw from events.** The page learns everything from server events in `handleEvent`. A control posts its change, and the event that comes back updates it, so every open page shows the same.
- **Draw again safely.** After a reconnect the server sends the whole state again, so drawing from an event must work whether it is the first time or the hundredth.
- **Save settings on the server**, in `.focus/config.json`, never only in `localStorage`. See the add-setting skill.

## CSS: source/web/style.css

- **Colours come only from the variables** at the top of `style.css`. A new colour goes in both palettes, `:root` and `:root[data-theme="dark"]`, and must read well in both.
- **Use `var(--accent)`** for what should follow the accent colour the user chose.
- **Buttons:**
  - Filled for the main action, `secondary` for the others, `small-button` inside panels.
  - `danger-button` (red) for Forget, Delete, Wipe and the like.
  - Every button is a pill with a Title Case label ("Review and Trust"). The base `button` rule rounds it, so never set a button's corners. Only menu items (`.menu-item`) are square.
- **Lists in Settings** show each item on one line. Anything more, such as a description, a command or an error, is a hover hint.
- **Group new rules** under a `/* Section */` comment like the others, and say why in a comment when a rule is not obvious.

## Code style

Use descriptive names (no `a`, `b`, `x` or a bare `index`), and put an empty line between blocks of logic, as in the Go code.

## Checking

1. Run `node --check` on each `.js` file you changed.
2. Build with `go build -o focus ./source`, since the page is built into the program. An open page reloads itself when it reconnects to the new build.
3. You cannot see the page. Tell the user what to look at, in both the light and the dark theme, rather than saying it looks right.

Done when: `node --check` and the build pass, and you have told the user what to look at.
