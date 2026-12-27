# System-wide nesting depth 6 and 1024-byte `member_path` (#4722)

- **What changed.**
  - Shared migration `services/elitea-main/migrations/shared/0447_widen_depth6_and_member_path_1024.sql` widens `execution_saved_child_definitions.member_path` to `1024` bytes and widens `ephemeral_agents_depth` to `depth BETWEEN 2 AND 6`. The migration is idempotent and needs no backfill.
  - `DefaultDelegationMaxDepth` rises from `4` to `6` for deployments that have not saved **Agent rules › Delegation**.
  - `agents.subagents_max_depth` accepts whole numbers `1` through `6`. The default stays `1`.
  - `max_ordinary_graph_scopes` rises from `4` to `6`, so a root pipeline admits 5 nested `Pipeline -> Agent` scopes under the 6-tier ceiling.
- **Who is affected.** Operators deploying `elitea-main` and `elitea-worker-rust`, and administrators configuring sub-agent or delegation depth.
- **What to do.** Run shared migrations and upgrade workers before you raise `subagents_max_depth` above `2` or save **Agent rules › Delegation** with default `6`. Rollback of `0447` is safe only if no rows have `octet_length(member_path) > 512` or `depth > 2`.
- **Delegation default.** An installation that never saved **Agent rules › Delegation** now shows and admits a maximum delegation depth of `6`, as the worker already did; an installation that saved the section keeps its saved value. The default in the docs changes from 4 to 6.
- **API contract.** `SubAgentLane.depth` and `SubAgentLaneChild.depth` now list `1` through `6` (before: `1`, `2`); nested lanes below depth 2 appear in `children`. The change is additive (a new enum member); the clients read lanes without a depth check. Generated clients are refreshed.
