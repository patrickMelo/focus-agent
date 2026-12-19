---
name: init
description: Writes or updates AGENTS.md, the model's instructions for this project. Use when: set up the project, write AGENTS.md.
---

AGENTS.md tells the model how this project works. Write what a new contributor needs on the first day, found in the project, not guessed. Do not run the build or tests unless the user asks: read how they are set up.

1. **Look at the layout** with focus__list, depth 2, and read the README.
2. **Find the commands.** Read the files that say how the project is built and checked, such as package.json, Makefile, pyproject.toml, Cargo.toml, go.mod, *.csproj, the CI workflows and CONTRIBUTING. Note the exact commands to build, test, lint and format.
3. **Find the conventions.** Read three or four typical source files and one test. Note the naming, the error handling, how tests are written, and what the code always does or avoids.
4. **Read the existing AGENTS.md**, if there is one, and keep what is still true.
5. **Draft it** with this skeleton, leaving out what any developer knows and what you could not confirm:

   ```
   # [Project name]

   [What the project is, in one or two lines.]

   ## Commands
   - Build: `...`
   - Test: `...`
   - Lint and format: `...`

   ## Layout
   - `folder/`: what lives there.

   ## Conventions
   - [A rule the code follows.]

   ## Rules
   - [What the project's docs say must or must not be done.]
   ```

6. **Show the draft** and ask before writing. Write it with focus__write only once the user agrees.

Done when: AGENTS.md is written with the user's agreement.
