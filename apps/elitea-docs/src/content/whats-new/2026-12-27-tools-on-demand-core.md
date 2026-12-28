---
date: 2026-12-27
---

## An agent with many tools sends a short list of them instead of every definition

When the tools of an agent are large, the worker now puts a short index of their names and summaries in the instructions, and sends the full definition of a tool only when the model reads it with `read_tools`. A tool is called with `call_tool`, and it runs like the tool itself: the same approval, checks and journal apply. A request that is small keeps sending every definition. Set `worker.runtime.toolSurface` to `full` to send every definition always. A run that continues with a different set of tools than the one a Claude model reasoned with is sent once more without that earlier reasoning when the provider refuses it, instead of failing; `elitea_worker_model_thinking_retries_total` counts it.

An author can turn on **Keep ready** for a toolkit or a module of an agent that is used in nearly every answer. The agent page shows about how many tokens it adds and warns when it does not fit the model; everything kept ready together takes at most a fifth of what the model can read. A model has a new setting, **Tools in requests**: **Automatic** (the default) or **Send all**. The module **Smart tools selection** is gone: the platform now does it by itself, and an agent that still has it stored keeps running. See [Keep tools ready for an agent](/how-tos/agents-pipelines/keep-tools-ready/) and [Choose how a model gets tools](/how-tos/administration/tools-in-requests/).
