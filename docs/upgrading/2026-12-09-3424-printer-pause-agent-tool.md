# Printer pause in a pipeline an agent calls (#3424)

**What changes.**

- When an agent calls a pipeline as a tool and the pipeline pauses at a Printer
  node, the Rust worker now publishes the pause as a reply card in the agent's
  chat and resumes the pipeline on the reply. Before, the call failed with "the
  nested agent execution failed".
- The worker records the Printer's text in the paused turn's private pipeline
  family (a new optional `printer_output` field).
- Where a Printer cannot pause for a reply (a Printer in a saved pipeline that
  the called pipeline runs as a node, or a parallel member call), the agent
  receives a non-retryable tool error with code
  `pipeline.printer_pause_unsupported` that names the pipeline and the node.
- A run whose pipeline root has an Agent node, where that agent has a pipeline
  tool containing a Printer node, is now refused when it starts with the detail
  `printer_pause_under_graph_root`, the same way static pauses are refused in
  that position.

**Who is affected.** Every deployment that runs the Rust worker. elitea-main,
the web app and the API contract do not change.

**What to do.** Roll every worker to the new release before users answer
Printer cards. A worker from an earlier release rejects the new family field,
so a reply that an older worker picks up during a rolling upgrade fails, and the
user must run the turn again. Pipelines used as described in the last bullet
need to move the Printer out of the agent's pipeline tool, or call that
pipeline from an agent chat instead of from an Agent node.
