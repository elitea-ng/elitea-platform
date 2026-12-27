# Orchestrator launch receipts and `orchestrator_launch` scope (#4718)

- **What changed.**
  - Shared migration `services/elitea-main/migrations/shared/0440_execution_delegated_launches.sql` adds the immutable `elitea_runtime.execution_delegated_launches` table (ADR-0068 UUID columns, additive; the foreign key to `execution_jobs` holds a short lock on that table while the empty table is created, bounded by a 5 second lock timeout).
  - `AdmitDelegatedLaunchRequestV1` adds optional fields `20..26`, and `AdmitDelegatedLaunchResponseV1` adds optional fields `18..21`. Existing reserved ranges stay unchanged.
  - `executionchildscope` adds the `orchestrator_launch` scope kind backed by the launch receipt. Existing `agent_native` scope checks stay unchanged.
  - Old Workers omit the new claim fields and receive an empty `launch_id`. New Workers that call an old Main receive an empty `launch_id` and fail closed on scope registration.
- **Who is affected.** Operators deploying `elitea-main` and `elitea-worker-rust`.
- **What to do.** Deploy `elitea-main` and apply migration `0440` before you enable Workers that register `orchestrator_launch` scopes. No configuration setting changes are required.
