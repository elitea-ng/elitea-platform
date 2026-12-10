# Printer pause in a pipeline an agent calls (#3424)

**What changes.**

- When an agent calls a pipeline as a tool and the pipeline pauses at a Printer
  node, the Rust worker now publishes the pause as a reply card in the agent's
  chat and resumes the pipeline on the reply. Before, the call failed with "the
  nested agent execution failed".
- The worker records the Printer's text in the paused turn's private pipeline
  family (a new optional `printer_output` field).
- Where a Printer cannot pause for a reply (a Printer in a saved pipeline that
  the called pipeline runs as a node, a call made from a Map item or Parallel
  branch, or a pipeline
  called by an Agent node of another pipeline), the agent receives a
  non-retryable tool error with code `pipeline.printer_pause_unsupported` that
  names the pipeline, the node and the reason. This happens only when the call
  reaches the Printer: such pipelines still start and run, and a call that
  routes past the Printer completes as before.

**Who is affected.** Every deployment that runs the Rust worker. elitea-main,
the web app and the API contract do not change.

**What to do.** Roll every worker to the new release before users answer
Printer cards. A worker from an earlier release rejects the new family field,
so a reply that an older worker picks up during a rolling upgrade fails, and the
user must run the turn again. No pipeline configuration needs to change.
