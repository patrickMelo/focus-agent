---
name: research
description: Answers a question that needs many files or web pages, through subagents, with sources. Use when: how or where something works.
---

Research fills a context with output you only need the conclusion of. Hand the reading to subagents and keep your own context for the answer.

1. **Split the question** into parts that can each be answered alone: one per area of the code, or one for the code and one for the web. Two to four parts is usually right; a small question needs one, and a single file or search you do yourself.
2. **Give each part to a subagent** with focus__subagent, one call each. It sees nothing of this conversation, so copy this brief and fill in the brackets:

   ```
   Find [what], because [why it matters]. Look in [folders, files, search terms or sites].
   Do not change any file. Answer with facts only, as a list, each with its path:line or URL.
   ```

   For example: "Find every place that reads the config file, because a key is being renamed. Look in src/. Do not change any file. Answer with facts only, as a list, each with its path:line."
3. **Check what does not fit.** If two answers disagree or one is vague, read the lines yourself, or send one narrower brief.
4. **Answer** with this skeleton:

   ```
   [The answer, in a few sentences.]
   **Details:** one line per fact, with path:line or URL.
   **Not confirmed:** what you could not check.
   ```

Done when: the answer is sent, every fact with its source.
