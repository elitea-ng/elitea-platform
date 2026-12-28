---
date: 2026-12-27
---

## An agent with many tools sends a short list of them instead of every definition

When the tools of an agent are large, the worker now puts a short index of their names and summaries in the instructions, and sends the full definition of a tool only when the model reads it with `read_tools`. A tool is called with `call_tool`, and it runs like the tool itself: the same approval, checks and journal apply. A request that is small keeps sending every definition. Set `worker.runtime.toolSurface` to `full` to send every definition always. A run that continues with a different set of tools than the one a Claude model reasoned with is sent once more without that earlier reasoning when the provider refuses it, instead of failing; `elitea_worker_model_thinking_retries_total` counts it. Asking `read_tools` for more than five names answers the first five and says which were left out. A definition that is still in the conversation is not repeated: the answer says it is already read and to call it, and such a repeat counts as a step. The instruction text shows no call written out, and says calls are made with the tool, not written as text.
