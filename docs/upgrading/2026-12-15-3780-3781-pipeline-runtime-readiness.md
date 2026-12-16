# Pipelines: Code node needs a code sandbox (#3780); static-interrupt resume with session tokens (#3781)

**What changed.**

- Saving or starting a pipeline whose YAML has a `type: code` node is refused
  with HTTP 422 and the usual `{"error": message}` body when
  the deployment serves no code sandbox (the same condition that makes
  `code_sandbox_languages` empty in `GET /elitea_core/runtime_capabilities`).
  The message names the node and says the deployment has no code sandbox.
  Deployments that serve a sandbox, and processes that never state one, are
  unchanged.
- If a Code node still reaches the worker without a sandbox, the run now ends
  with the registered `PIPELINE_NODE_TYPE_NOT_AVAILABLE` message instead of
  the generic "Configuration type is not supported.".
- The Continue request of a paused `interrupt_before` / `interrupt_after`
  pipeline is no longer refused when the first turn carried session MCP
  tokens. The worker reads the static-resume marker before it looks at the
  frozen tokens.

**Operators.** No migration and no configuration. A pipeline already saved with
a Code node on a deployment without a sandbox cannot be saved again until the
node is removed or the sandbox is added.

**API clients.** Pipeline version writes and run starts have a new 422 refusal; the
message names the node and says the deployment has no code sandbox. The error
body has no code field, so match on the status and the message. The OpenAPI
contract is unchanged.
