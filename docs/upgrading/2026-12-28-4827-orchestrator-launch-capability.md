# Orchestrator launches now pause and resume inside the chat (#4827)

- **What changed.**
  - A saved agent or pipeline started with `launch_capability` can now pause for a person (`ask_user`, a tool approval, a guardrail, a static interrupt or a nested pause). The chat waits, and the answer resumes the same launch. Before, such a pause ended the launch with a message.
  - Each launch is bound to the live claim of the run and to the launch receipt that `elitea-main` issues. A launch without a valid receipt is refused.
  - `launch_capability` now refuses an argument it does not know, a task longer than the task limit, and text with NUL bytes. Delegation grants in the state `stale` are refused. Only `approved` grants are accepted.
  - A saved pipeline with `parallel` or `map` nodes still cannot run under the chat Orchestrator.
- **Who is affected.** Operators who run `elitea-worker-rust` with the Orchestrator turned on in chat.
- **What to do.** Run `elitea-main` v9.0.0 or later before you deploy this worker. Those versions contain migration `0440` (`execution_delegated_launches`, #4718). With an older `elitea-main` the worker refuses every `launch_capability` call. No setting changes.
