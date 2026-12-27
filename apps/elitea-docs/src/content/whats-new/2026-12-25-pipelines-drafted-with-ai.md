---
date: 2026-12-25
---
## Draft a pipeline, or a change to one, with AI

**Build with AI** on a new pipeline and **Edit with AI** on a saved one now draft the flow from a description. The review lists every code, toolkit, MCP, secret, agent and pipeline item the draft adds, and you accept each one before **Apply to Editor**. Nothing is saved until you save. A change to a saved pipeline touches only the steps it names: your comments, their order and all other values stay as they are. The review shows invisible characters as markers, ties each draft to the saved version it was made for, and counts a comment-only change in the editor as an unsaved change. Each click makes at most two model calls, and the model does not write HTTP or database nodes. See [Build and edit a pipeline with AI](/how-tos/agents-pipelines/build-pipeline-with-ai). The same drafts are available through the API (`generate_pipeline_draft`, `edit_pipeline_draft`).
