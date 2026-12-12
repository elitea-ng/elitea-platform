---
date: 2026-12-12
---
## Pipeline run details list every step

The run timeline of a pipeline now lists Printer, Router, Decision and State modifier nodes as steps of their own. A Printer step used to be missing, and its result was shown on the step before it. A State modifier that follows an LLM node now shows, as **Before**, the values the LLM node left. The conversation messages are not recorded in the run state, so the step says so instead of showing two empty boxes.
