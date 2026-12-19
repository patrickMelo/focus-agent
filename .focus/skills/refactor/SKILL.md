---
name: refactor
description: Restructures code or makes it faster without changing what it does, in checked steps. Use when: refactor, clean up, optimise.
---

The code's behaviour stays exactly the same: no new features and no bug fixes on the way. The tests prove it, before, after every step, and at the end.

1. **Choose the kind.**
   - **Restructure:** rename, move, split, merge or clean up code.
   - **Speed up:** make something faster or use less memory.
   Ask if it is unclear.
2. **Run the tests** that cover the code with focus__shell. If they fail before you start, stop and tell the user. If there are none, say so and offer to write some first.
3. **Find everything it touches** with focus__search: every caller, import, reference and string that names what will change, in code, docs, configs and tests.
4. **For a speed-up, measure first.**
   - Agree on a number with the user: a command's time, a request's time, or memory.
   - Find or write a repeatable measurement: the project's benchmarks, or a timed command.
   - Run it three times, and note the middle result.
   - Find where the time goes, by timing the parts or with the project's profiler. Change only what the measurement points at.
5. **One step at a time.**
   - For more than a few files, show the steps to the user first.
   - Make one change, then run the tests, and for a speed-up the measurement.
   - If the tests fail, fix or undo the step before the next one.
   - Undo a speed-up that is not clearly faster.
6. **If you find a bug, note it** and leave it for after.
7. **Finish:** run the whole test suite and the project's linter, then report:

   ```
   **Changed:** what moved, was renamed or was rewritten, file by file.
   **Measured:** before and after, for a speed-up.
   **Tried and undone:** what did not help.
   **Bugs noticed:** path:line, left as they were.
   ```

Done when: the tests pass, the report is sent, and behaviour is unchanged.
