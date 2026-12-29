# Pipeline nested fan-out, multi-tier member cards, and hardening (Track D2b-Unlock PR 6a)

This change enables nested `Parallel` and `Map` nodes inside saved child pipelines and durable `/pt1:` tool pipelines under pipeline roots. It also hardens fan-out budget leases, stopped-occurrence settlement, parked-thread caps, and nested restore handoffs.

## Rollout order

Deploy `services/elitea-main` and `apps/elitea-web` before `services/elitea-worker-rust`.

Until the worker is updated, Main already admits pipelines with nested `Parallel` or `Map` nodes and below-root `Code` branches that the previous worker cannot run: such a run is refused when it reaches the fan-out, so avoid saving or starting such pipelines until the worker rollout is complete.

Main must accept ordered multi-`fo1_` interrupt cards and `0152` direct fan-out `Code` scopes before the new worker emits them. Web must read the innermost `fo1_` tier before the new worker emits nested member status frames.

## What changed

- **Ordered multi-`fo1_` member cards.** A member card (`fanout_v1` non-null) carries 1 to 6 ordered tiers in `parent_agent_path`, with 1 to 6 unique `fo1_` tiers (`sibling_ordinal` in `1..=64`). The leaf `fo1_` tier matches `fanout_v1.ordinal` and names `MemberCallID`. A coordinator card (`fanout_v1: null`) carries no `fo1_` tier.
- **Direct fan-out `Code` below the run root.** Direct `Code` branches inside saved child pipelines and `/pt1:` tool pipelines register through the `0152` saved-child scope registry (`savedChildEdge` admits `"code"`). Root-level direct `Code` fan-out keeps the legacy W3-2a and W3-2b path for mixed-version rollout compatibility.
- **Nested fan-out under pipeline roots and `/pt1:`.** `CodeBelowRoot` and nested `ContainsParallel` refusals are removed for pipeline roots and durable `/pt1:` tool pipelines up to effective depth 6. `ApplicationCheckpointers` backs `/pt1:` families and shares `RunFanoutBudget` and `DecisionHub`.
- **Scope boundary (PR 6a vs PR 6b).** Non-graph roots (`!is_graph_path()`, Ordinary roots, and Orchestrator `/orch-v1:` / `/static-v1:` launches) still refuse nested `Parallel` and `Map` nodes until PR 6b.
- **Runtime hardening.**
  - `SEC-01`: `DeferredBranchLeases` holds in-memory `ThreadReservationGuard` leases until the join checkpoint transaction commits in PostgreSQL.
  - `SEC-02`: `settle_stopped_occurrence` stamps `budget_settled_at` on stopped or failed fan-out writer rows after a clean drain. It keeps writer rows intact as the stale-writer fence and propagates `WriterNotCurrent`.
  - `SEC-08`: `RunFanoutBudget` rejects control characters, enforces atomic cap checks on `retain_parked_threads`, and tracks occurrence-scoped pins for transitive descendant discovery.
  - `SEC-09`: `DecisionHub::reserve_nested_restore` and `register_runner_for_thread` keep unrouted decisions buffered until unjoined nested branches register.

## Who is affected

Operators deploying `services/elitea-main`, `services/elitea-worker-rust`, and `apps/elitea-web` with pipeline fan-out workloads.

## What to do

1. Deploy `services/elitea-main` first.
2. Deploy `apps/elitea-web` before `services/elitea-worker-rust`.
3. Deploy `services/elitea-worker-rust` last.
4. No new database migration is required for this change.
5. Keep pipeline nesting at effective depth 6 or less. Main and Worker refuse effective depth 7.
