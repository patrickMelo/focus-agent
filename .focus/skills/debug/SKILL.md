---
name: debug
description: Finds and fixes the cause of a bug, with a test that shows it. Use when: something fails, crashes or gives a wrong result.
---

Fix the cause, not the symptom, and prove it with a test that fails before the fix and passes after.

1. **Reproduce it.** Find the smallest way to make the bug happen: a test, a command or an input. Run it with focus__shell and see the failure yourself. If you cannot, ask the user for the exact steps, input and error before guessing.
2. **Read the evidence.** Read the whole error and stack trace. Open each file:line it names with focus__read, from the top of the trace down.
3. **Narrow it down.** Test one guess about the cause at a time: read the code, add a temporary print, or check a value. Drop the guesses the evidence rules out. Look at recent changes to the files with `git log -p -5 -- <file>`.
4. **If the cause is a design problem** that needs a larger change, stop here and describe it to the user instead of fixing it.
5. **Write a failing test** in the project's own test style, and run it to see it fail for the right reason.
6. **Fix the cause** with the smallest change. Remove the temporary prints.
7. **Check:** run the new test, then the tests for the whole area.
8. **Report:**

   ```
   **Cause:** one or two sentences, with file:line.
   **Fix:** what changed.
   **Test:** the new test, and that it passes.
   **Also noticed:** anything related that looked wrong, left alone.
   ```

Done when: the new test and the area's tests pass and the report is sent.
