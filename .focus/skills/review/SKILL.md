---
name: review
description: Reviews code for security, bugs, performance or size, and reports, changing nothing. Use when: asked for a review or audit.
---

A review reports problems with proof. Change no files, and fix nothing until the user says which findings to fix.

1. **Choose the focus.** Security, bugs, performance, size, or all four. Take it from the user's words: "review" alone means bugs; "full review" means all four. Ask if it is unclear.
2. **Choose the scope.**
   - If the user named a change, a branch or files: review those. For a change, run `git status` and `git diff`; for a branch, `git diff <default branch>...HEAD`, finding the default branch with `git branch -a`.
   - Otherwise review the codebase: list it with focus__list, depth 2, and pick the folders that hold the code.
3. **Read AGENTS.md**, for the rules the code must follow.
4. **Hand each focus to a subagent** with focus__subagent, one call per focus. Copy this brief, fill in the brackets, and paste that focus's checklist from below:

   ```
   Review [the files or folders] of this project for [focus]. Do not change any file.
   Project rules that apply: [rules from AGENTS.md, or "none"].
   Look for:
   [the checklist for this focus]
   Answer with a list only, most severe first, one line each:
   path:line | the problem | when it happens | the fix | confirmed or plausible
   ```

   For a short diff or one small file, skip the subagents and review it yourself.
5. **Check every finding** by reading its lines with focus__read. Drop what the code does not bear out. Report a problem found twice only once, under the more severe focus.
6. **Report** with this skeleton, leaving out the sections of focuses you did not review:

   ```
   ## Security
   1. path:line: the problem. When: how it happens. Fix: the change.
   ## Bugs
   ## Performance
   ## Size
   ## Fix first
   The three to five findings to fix first.
   ## Not covered
   What was not read or could not be confirmed.
   ```

   Then ask which findings to fix.

## Checklists

- **Security:** input from outside (requests, arguments, files, environment, uploads) reaching a query, a shell command, a file path, HTML or a redirect; authentication or permission checks that can be skipped; secrets in code, committed files or logs; unsafe deserialisation; weak or home-made cryptography; dependencies with known vulnerabilities (run the project's audit command if it has one).
- **Bugs:** wrong results; unhandled errors and edge cases (empty, zero, missing, very large); crashes; races and deadlocks; resources never closed; data loss; error paths that leave bad state; callers broken by a change; docs that contradict the code. No style remarks unless a project rule is broken.
- **Performance:** work repeated inside loops (queries, file reads, compiling patterns); N+1 queries; nested loops over large data; whole files or results held in memory; network or disk calls inside a lock or on the main thread; expensive results never cached, or caches that never shrink. Skip code that runs rarely or on small data.
- **Size:** dead code (search for every name before calling it unused); the same logic written twice; code that rebuilds what the standard library or a dependency does; abstractions with one user; options nobody sets; dependencies barely used. Give the lines each removal saves.

Done when: the report is sent and you have asked which findings to fix.
