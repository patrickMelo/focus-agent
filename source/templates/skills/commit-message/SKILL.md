---
name: commit-message
description: Writes a commit message in this repository's style, and commits. Use when: asked to commit, or to write a commit message.
---

Commit only when the user asked for it in this conversation. Never push unless they asked for that too.

1. **See what changed:** run `git status --short` and `git diff --stat`. Run `git diff` on the files you did not change yourself in this conversation, so the message covers them too.
2. **If files look unrelated**, such as scratch files, secrets, `.env` files or local settings, ask whether to include them instead of guessing.
3. **Learn the style:** run `git log --oneline -15` and `git log -3`. Note any prefix such as `feat:`, the length and mood of the summary line, and how bodies are written.
4. **Draft the message** in that style, or else this way:

   ```
   Summary in the imperative mood, at most 60 characters, no full stop

   What changed for the user and why, wrapped at 72 characters. A
   paragraph for one change; "- " bullets for several.
   ```

   Say which functions were edited only if that is the point.
5. **Save the draft** to `.git/COMMIT_MESSAGE_DRAFT` with focus__write.
6. **Commit with that file**, so the line breaks survive. Name each path that belongs in the commit:

   ```sh
   git add path/one path/two
   git commit -F .git/COMMIT_MESSAGE_DRAFT
   rm .git/COMMIT_MESSAGE_DRAFT
   ```

7. **Show the result** with `git log --oneline -1`.

Done when: the commit is made and shown, and nothing was pushed unless asked.
