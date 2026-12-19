---
name: milestone
description: Runs a milestone from a file of tasks, one per turn: research, build, then review. Use when: a milestone or a large goal.
---

A milestone is too long to keep in mind, so its state lives in a file. Each turn, do one task from the file, write down what it gave, and stop.

## Every turn

1. **Find the milestone file.** The user names it, or look in docs/milestones/ with focus__list. If there is none, start one (below).
2. **Read it** with focus__read.
3. **Take the first task not ticked.** If its phase heading does not say "(approved)", show the user that phase's tasks and ask for approval instead. When they approve, add "(approved)" to the heading.
4. **Do the task**, as its phase says below.
5. **Write the result under the task**, indented: findings with path:line or URL, or what changed and which tests ran. Then tick it: `- [x]`.
6. **Stop and report** in three lines: the task done, what it found or changed, and the next task.

If a task shows the plan is wrong, write why under **Decisions**, and ask the user before going on.

## A new milestone

1. **Agree on the goal** and what is out of scope with the user. Ask where to keep the file, suggesting docs/milestones/<name>.md.
2. **Write the file** with focus__write, using this skeleton:

   ```
   # Milestone: [name]

   **Goal:** [what will be true when it is done]
   **Out of scope:** [what it leaves out]
   **Started at:** [the output of git rev-parse --short HEAD]

   ## 1. General research
   - [ ] [A broad question about the code or the sources]

   ## 2. Specific research
   Drafted when phase 1 is done.

   ## 3. Implementation
   Drafted when phase 2 is done.

   ## 4. Review
   - [ ] Review the milestone's changes for security, bugs, performance and size
   - [ ] Fix the findings the user picks

   ## Decisions
   - [What the user decided, and why]
   ```

3. **Ask the user to approve** the phase 1 tasks, then stop.

## The phases

1. **General research:** two to four broad questions: what exists in the code, what the sources say. Answer each with a subagent, as the research skill does: load it with focus__skill if the project has it.
2. **Specific research:** when phase 1 is done, draft precise questions from its findings into phase 2, and ask for approval. Answer them the same way.
3. **Implementation:** when phase 2 is done, draft the tasks into phase 3, in the order they can be done. Each is a change small enough for one turn, naming the files and the test that shows it works. Ask for approval. For each: make the change and run the tests. If a task is bigger than it looked, split it in the file and do the first part.
4. **Review:** load the review skill with focus__skill, with all four focuses. Its scope is `git diff [Started at]` with the commit from the file. Write the findings under the task, ask which to fix, and add those as tasks after it.

Done when: every task in the file is ticked and the user has seen the review's findings.
