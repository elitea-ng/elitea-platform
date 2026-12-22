---
date: 2026-12-21
order: 3
---

## Pipelines say what to correct, and a schedule can say what happens at an approval

When a pipeline cannot start because its definition has an error, the message now names the node or the state variable and the reason. The editor shows two more of these errors before you save: a default value of the wrong type, and an input mapping that an LLM node does not have. When the prompt of a node is too large, the message names the node, the size and the limit.

Toolkit nodes are more reliable. A tool that needs a model, for example to describe images, uses the pipeline's model. A tool without arguments is no longer called with one. **On error** also applies to a tool that changes data when the service refused the request; when it is not known if the change was made, the pipeline still stops. See [Pipeline structure](/how-tos/pipelines/structure).

The schedule of a pipeline has a new setting, **When a step needs an approval**: end the run, skip the step and continue, or notify you and wait. An exported pipeline with an automatic token limit can be imported again.
