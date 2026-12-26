---
date: 2026-12-25
---
## Draft a pipeline with AI

You can now ask for a pipeline in words and have it drafted for you, or ask for a change to a pipeline you already have. A draft is only a proposal: nothing is saved, and no toolkit, secret, rule or agent is created. Each click makes at most two model calls, which are counted against the budget of the project. A draft lists what it would add to the reach of the pipeline, such as code, toolkit, agent and pipeline nodes and new links between them, and each item needs your acknowledgement before the draft is applied. This is available through the API now; the screens follow. See `generate_pipeline_draft`, `edit_pipeline_draft` and `pipeline_schema` in the API reference. A change to a saved pipeline is written into its text line by line, so the nodes, comments and values you did not touch stay exactly as they were; a draft can also refer to a secret you may read, by its `{{secret.NAME}}` reference, and the list shows each one.
