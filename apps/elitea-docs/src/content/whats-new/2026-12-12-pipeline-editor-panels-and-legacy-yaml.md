---
date: 2026-12-12
---
## Pipeline editor: Default output, Editor notes and older pipeline YAML

**Decision nodes show their Default output.** The Decision node panel has a **Default output** select under **Decision outputs**. It shows the node's `default_output`, and picking another node moves the default-output connection on the canvas. Before, you could set it only by dragging from the card. See [Control-flow nodes](/how-tos/pipelines/nodes/control-flow-nodes#decision).

**A new pipeline needs only a Name.** **Save** on the New pipeline form is enabled once the pipeline has a name; the description is optional, as it is on the server. Agents still need a description.

**Editor notes.** The pipeline editor has an **Editor notes** section for notes about the version. They are saved with the version and never sent to a model. See [Pipelines](/menus/pipelines#editor-notes).

**Older pipeline YAML saves.** An Agent node that maps `chat_history` (older pipelines do) no longer blocks **Save**: the mapping is ignored and the agent gets no `chat_history` variable. A state variable of type `json` is read as `dict` and shown as **Json**, instead of blocking **Save**. See [Pipeline structure](/how-tos/pipelines/structure#state-the-pipelines-memory).
