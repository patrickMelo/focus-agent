---
name: go-check
description: "Checks the Go code before a change is called done: format, vet, test and build. Use when: after editing a .go file, or asked to check, verify or test."
---

Run these from the project root with focus__shell, one at a time. Fix what each one finds before the next.

1. **Format:** run `gofmt -l source`. If it lists files, run `gofmt -w` on exactly those files.
2. **Vet:** run `go vet ./source`. Fix every report; never silence one.
3. **Test:** run `go test ./source`. If a test fails, read the failure, fix the cause, and run the tests again. Never change a test just to make it pass, unless the user asked for the new behaviour.
4. **Build:** run `go build -o focus ./source`. This also builds the page into the program.
5. **Page:** if you changed a file in `source/web/`, run `node --check` on each `.js` file you changed.

Then reply with one line per step:

```
- gofmt: clean
- vet: clean
- tests: ok
- build: ok
- page: clean, or not changed
```

If a step still fails, say which one, and paste the error lines.

Done when: every step is clean, or the reply says which step failed and why.
