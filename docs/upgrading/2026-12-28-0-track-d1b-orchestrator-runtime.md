# Orchestrator `launch_capability` runtime and durable pause/resume (Track D1b)

- **What changed.**
  - `elitea-platform-rpc` now sends `AdmitDelegatedLaunchRequestV1` claim and call-lineage fields (`20..26`) and reads `AdmitDelegatedLaunchResponseV1` receipt fields (`18..21`).
  - `elitea-worker-rust` binds each `launch_capability` call to the live claim, fence token, persisted model-event lineage, and Main-issued launch receipt. Missing or malformed receipts fail closed and refund the local spawn reservation.
  - Delegation verification now enforces `callee_version_id` and `governed`, rejects `stale` grants, and increments `parent_delegation_scope` depth.
  - `RegisteredSavedChildScopeProvider::for_orchestrator_launch` matches Go `OrchestratorLaunchChildThread` (`/orch-v1:`). Saved pipeline tools called by a launched saved agent chain `parent_scope` instead of dropping it to `None`.
  - The worker wires the parent event sender, resume coordinator, dynamic presentation catalog, and steering lease into `LaunchMaterializationDeps`, honors `effective_llm_settings`, and removes the `orchestrator.child_pause_unsupported` guard so static interrupts, Printer pauses, `ask_user`, guardrails, and nested pauses suspend and resume inline.
  - Saved pipelines that contain `parallel` or `map` nodes remain unsupported under chat orchestrator.
- **Who is affected.** Operators running `elitea-worker-rust` with unpinned chat Orchestrator mode enabled.
- **What to do.** Ensure `elitea-main` includes migration `0440` (`execution_delegated_launches`) from #4718 before deploying this worker. Older `elitea-main` versions return an empty `launch_id`, and this worker refuses those launches.
