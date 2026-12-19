---
name: onboarding
description: Explains how the codebase is organised and works, changing nothing. Use when: how the code works, where to start, an overview.
---

Give the user a map: what the parts are, how they connect, and where to look first. Change no files, and cite file:line for every claim.

1. **Read AGENTS.md and the README**, then look at the layout with focus__list, depth 2.
2. **Find the entry points** with focus__search: the main function or file, the server's routes, the commands, the exported API, whatever starts the program.
3. **Follow one typical path**, such as a request, a command or a user action, from where it enters to where it ends. Note each file and function it passes.
4. **For a large codebase**, hand each area to a subagent with focus__subagent, using this brief:

   ```
   Explain [folder] of this project. Do not change any file.
   Answer with: its purpose in one sentence; its main files, one line each; how it talks to the rest of the code. Give path:line for each point.
   ```

5. **Answer** with this skeleton:

   ```
   [What the project does, in two or three sentences.]
   **Main parts:** one line each, with its folder.
   **A typical path:** numbered steps, each with file:line.
   **Build, run and test:** the commands, if the project says.
   **Where to start:** for the user's question, if they asked one.
   ```

Say so when something is unclear rather than guessing.

Done when: the overview is sent, with file:line for every claim.
