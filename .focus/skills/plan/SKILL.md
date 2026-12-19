---
name: plan
description: Researches a change and plans it, or writes a spec document, before any code. Use when: a feature, a design, a spec or RFC.
---

A plan lets the user correct the approach while it is cheap to change. Edit no file until the user approves.

1. **Choose the form.**
   - A **spec** if the user asked for a spec, a specification, a design document or an RFC: a document to keep.
   - Otherwise a **plan**, given in your answer.
   For a one-line fix or a change the user described exactly, skip this skill and make the change.
2. **Read the code.**
   - Read AGENTS.md, the code the change touches, and the code that calls it.
   - Find every caller, and every place that must change with it, with focus__search.
   - Find how the project already does similar things, and the tests that cover the area.
3. **Research what the code cannot tell you**, for a spec or an unfamiliar library: give each question to a subagent with focus__subagent, using this brief:

   ```
   Find [what], for [why it matters]. Look in [folders, files or sites].
   Do not change any file. Answer with facts only, each with its path:line or URL.
   ```

   Do a single search or file yourself.
4. **Write it** with the skeleton for its form, leaving out a section that does not apply.

   A plan, short enough to read in a minute:

   ```
   **Goal:** what will be true when it is done.
   **Approach:** how, and why this way; a real alternative and why not.
   **Changes:** each file, and what changes in it.
   **Tests:** what will be added or run.
   **Risks:** what could break, and what you are unsure of.
   **Questions:** the decisions that are the user's.
   ```

   A spec, in Markdown:

   ```
   # [Topic]
   ## Summary
   ## Background (what exists today, with path:line)
   ## Goals and non-goals
   ## Requirements (numbered, each testable, with "must" or "should")
   ## Design (data, interfaces, formats, flows, errors, limits)
   ## Alternatives considered (and why not)
   ## Security, performance and compatibility
   ## Testing (how each requirement is checked)
   ## Open questions
   ## References (files and URLs)
   ```

5. **Stop and ask.** For a plan: ask the user to approve or change it. For a spec: show the draft, suggest where to save it (the folder the project keeps docs in, such as docs/), and write it with focus__write only once they agree.
6. **After approval, follow the plan.** If it turns out wrong, stop and say what changed before going on.

Done when: the user has approved the plan and it is carried out, or the spec is saved where they chose.
