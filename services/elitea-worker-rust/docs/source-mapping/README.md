# Source-to-Rust mapping

The [model-change resilience, typed refusals & reasoning defaults mapping](model-resilience-errors-20261208.md) records Wave 5A: retired/changed model fallback across Web pickers/settings/send helpers, Main admission/summary/continuation/idle-compaction revalidation (`default_summarization` fallback order, `max_tokens` clamping, sampling-restricted temperature stripping), ad-hoc `dummy`+`override` merge validation, typed `StartRefusal` SQL diagnosis & structured operator logs, and shared migration `0354` (`gpt-6-chat` / `gpt-6` / dotted `gpt-5.1+`).
The [multi-step pipeline builder & on-demand docs mapping](pipeline-builder-docs-20261207.md) records the Wave 4C PR 3-D delivery: `get_pipeline_docs` / `builder_ref` docs, tenant-scoped `pipeline_draft_sessions` (`0258`), atomic batch DAG authoring, validation/amplification/secrets/authz enforcement, and §2 recovery guarantees.
The [Code live canvas terminal mapping](code-live-canvas-terminal-20261008.md) records the matching-run callback correction and its separate deployment requirements.
The [pending preparation Stop mapping](code-pending-stop-owner-recovery-20261008.md) records accepted Worker-loss recovery and normal reloaded History.
The [preparer cancellation boundary](code-preparer-cancellation-boundary-20261008.md) separates verified UI Stop from the internal diagnostic and records a pending scope decision.
The [live owner recovery mapping](code-live-owner-recovery-20261008.md) records the original JavaScript result after Worker and Supervisor loss.
The [compiled publication mapping](code-compiled-publication-main-recovery-20261008.md) records the original compiler receipt after Main loss and normal browser reload.

These ledgers map observable Elitea behavior to concrete Rust ownership. They
are compatibility evidence, not a byte-for-byte port plan.

The evidence has three equal, complementary implementation sources:

1. the current platform Python worker owns the executable interpretation of the
   language-neutral protobuf contracts, control/output gRPC lifecycle,
   `NodeEventV1` bridge, result/artifact binding, delivery fencing, spool replay
   and settlement;
2. `elitea-sdk` owns most agent, configuration, toolkit and indexing business
   behavior;
3. Centry `indexer_worker` owns current application/ad-hoc invocation,
   continuation, callback, orchestration, indexing and UI-compatibility behavior.

The `.proto` files are the schema authority, but schema inspection alone is not
enough: the Python worker's validators, lifecycle code and tests define how the
contract is safely executed today.

Source snapshot used for the initial reconstruction inventory:

| Source | Revision |
| --- | --- |
| `elitea-platform` language-neutral contracts and Python worker | `4a553cee4302c863a562232f1b6b9964d5237357` |
| `elitea-sdk` | `fd6c01be2afcc696cce68b430fa1d89ddba3ae21` |
| Centry `indexer_worker` | `67d65b0dbbb8dbe2d590e8ecfe8ec13cd96998fa` |

Every implementation slice must update its rows in the same commit. Status has
one of these meanings:

- `planned`: target ownership is proposed, but the Rust file does not yet
  exist;
- `foundation`: the file exists and proves only the behavior named in the row;
- `partial`: some observable behavior is implemented, with missing gates listed;
- `blocked`: the current language-neutral or cross-service contract cannot
  express or consume the behavior end to end;
- `ported`: all named behavior, policy, error, cancellation, and differential
  tests pass;
- `intentional deviation`: Rust deliberately improves or retires an
  implementation detail while preserving the documented product contract.

A row is never `ported` based only on compilation or final-answer similarity.
The proof must cover the relevant wire shape, state transition, event ordering,
authorization, failure behavior, and recovery boundary.

Detailed ledgers:

- [Wave 4A — V3 UI/UX Polish, Chronological Timeline, `Message from:`, Secure Interactive HTML Preview, and Reload Error/Attachment Fidelity](ui-v3-polish-20261207.md) resolves live SSE `toolOutputs` attachment settlement (`AnswerAttachments.tsx`), failed-tool error reload & opaque modal backdrops (`ToolModal.tsx`, `ActionView.tsx`, `BaseModal.tsx`, `agent_trace.go`), chronological `Parallel` & `Message from:` rows inside `Worked for` (`subAgentAnchors.ts`, `CloseAgentMessageRow.tsx`, `ApplicationAnswerThinkingTimeline.tsx`, `SubAgentLaneCard.tsx`, `stepCategory.ts`, `toolActionLaunch.ts`), null-origin `/app/preview-sandbox.html` + `Preview`/`Code` toggle (`preview-sandbox-security-headers.conf`, `IsolatedHtmlPreview.tsx`, `HtmlPreviewModal.tsx`), responsive `1440x900` transcript workbench + real `Task brief` + Markdown `Final report` + deduplicated thoughts (`transcriptViewerContext.tsx`, `transcriptCloudLanes.ts`, `TranscriptViewerRows.tsx`), and composer keyboard/label/duration/pending-brief polish (`PlusChatButton.tsx`, `MentionToolItem.tsx`, `ApplicationAnswer.tsx`, preserving single-row composer layout for `useAgentEditorPanelFit` and visual baselines) (`192/192` Vitest files / `1946` passed, `tsc`, `oxlint`, `check-budgets`, `theme-gate`, `check-layer-cycle`, `check-dead-code`, `i18n-backfill`, `build:app`, `go test`, `govulncheck` green; live stack browser check deferred).
- [Unified `elitea_core/builder` Internal MCP, Internal OBO Run Token, and Chat Trace Inspection (PR 3-B)](unified-elitea-builder-obo-20261204.md) adds tenant migration `0257_builder_changesets.sql` (`builder_changesets` + `30m` TTL + two-phase leased `ClaimApply`/`CompleteApply`/`ReleaseClaim` + partial pending index `WHERE NOT applied` + `001_initial.sql` convergence), signed `eio1.` internal OBO run tokens (`internal_obo.go`, fail-closed non-dev startup key check incl. SAML/OIDC, `AuthType: "internal_obo"` principal/RBAC validation, `VERDICT_TTL_S <= 5s`, `target_projects <= 16` unique, strict `ENDPOINT_OPERATIONS` allowlist, `CREDENTIALS_VIA_FORM` refusal of `material_in`/`material_out` and raw-secret smuggling, `GetEliteaClientToken` minting -> `InternalOboMcpConnector`, HTTP `/app/{projectID}/mcp/*` + full gRPC `InternalToolService` enforcement preserving actor bearers on `InvokeToolkit`), unified `elitea_core/builder` (`builder_find`, `builder_read`, `builder_propose`, `builder_apply`, `builder_ref` with `jsonschema/v6` checks, entity-specific RBAC, `pipelinelimits` + `applicationcomposition` cycle refusal, optimistic `base_revision` locks, backup versions, user-only `ConfirmChangeset` REST endpoint in `v2.yaml` / `oapi-codegen@v2.7.2`, `audit.Event`), `get_chat_trace_steps` (`<= 50` steps / `<= 32 KiB`, uniform `404`, rune-safe truncation, fail-closed deep RE2 secret redaction), and Rust `elitea_builder` + `InternalRunToken` resource/structured scrubbing (`go test -race` across 19 packages, `govulncheck`, `cargo clippy -D warnings`, `cargo test` `1963` + `6` + `62`, `cargo deny advisories ok`; DB-gated PG integration tests skipped without `ELITEA_TEST_DATABASE_URL`, no browser stack run).
- [`v3` Calm Transcripts & Subagents UX + Isolated Null-Origin HTML Preview (PR 3-A)](calm-transcripts-subagents-ui-20261204.md) preserves coordinator `thinking_step` rows and real statuses across reloads (`useConversationTraceSteps.ts`, `traceSteps.ts`, `toolActions.ts`, `traceStepDetail.tsx`), introduces the chronological calm activity rail (`Worked for Xs`, plain-text `Thought for Ns` lazy hydration without `Inspect JSON`, semantic Context/Skill/MCP/Toolkit rows, unified delegation pills, `Parallel` and `Map -> Reduce` brackets), adds the platform-wide flat Execution Tree + right-side Transcript Viewer + live `Runs (N)` / `N running · M need you` status pill (`ChatMessageList.tsx`, Phase-2 `Steer` cleanly gated), upgrades `ToolModal` with split `Input | Output` copy panes + clickable bounded artifact chips, and isolates `.html` artifact previews inside a null-origin `<iframe sandbox="allow-scripts">` with strict meta CSP and `2 MiB` fallback (`169/169` Vitest files / `1705` passed + `2` expected fail, `typecheck`, `oxlint --deny-warnings`, `theme-gate`, `check-budgets`, `check-dead-code`, `check-testid-namespace`, `i18n-backfill --check` green; `W3A-UI-01` & `W3A-UI-02` hardened; live `w3a-rehearse` browser verification pending coordinator stack run).
- [Chat Message View, Thinking Steps Panel, `ask_user` UI, HITL Approval Cards, and Static Pause Card Polish (Track D)](web-chat-thinking-hitl-polish-20261202.md) aligns `apps/elitea-web/src/features/chat-messages/ui/` (`ApplicationAnswer`, `UserMessage`, `AnswerContent`, `AnswerMessageItems`, `ApplicationAnswerActions`, `ApplicationAnswerThinking`, `ActionView`, `SubAgentAccordion`, `PersistedMessageTrace`, `CloudSubAgents`, `AnswerQuestionsControl`, `QuestionRow`, `AskUserAnswerSummary`, `ChatHitlActions`, `BlockWithCommentControl`, `ChatContinue`, `StaticPauseCard`) with `EliteaUI` card chrome/typography/hierarchy and ADR-0062 semantic tokens (`role.*`, `theme.vars.shape.*`, spacing scale numbers), preserving `StaticPauseCard` separated content/guidance blocks with no textbox (`354/354` `chat-messages/ui` Vitest tests, `96/96` targeted tests, `typecheck`, `lint --deny-warnings`, `theme-gate` reducing global ratchet debt, `check-budgets`, `check-testid-namespace`, `i18n-backfill --check`, `check-layer-cycle`, `check-dead-code`, production Vite build + bundle secret/budget checks green; real-browser stack rehearsal deferred).
- [Skills Package Files, Spec Frontmatter & Hardened ZIP/Plugin Import/Export (Track C, PR 6)](skills-packages-frontmatter-20261202.md) adds tenant migration `0256_skill_package_files_and_spec.sql` (`skill_version_files`, `skill_file_content_refs`, `skill_versions.{manifest_sha256, frontmatter_json, run_settings}`), bounded POSIX path validation (`references/`, `scripts/`, `assets/`, `10 MiB`/`30 MiB`/`500` caps), hardened `.zip`/`.skill`/`.claude-plugin/plugin.json` archive handling (`zip_safety.go`), Agent Skills Spec frontmatter + `elitea-*` metadata round-tripping (`frontmatter.go`), object-store ref-counting & SHA-256 verification (`skills_package_files.go`), §3a `64`-case router RBAC matrix (`router_skills_authz_test.go`), and Web Skills UI (`SkillFilesTab`, `SkillSettingsSection`, `.skill`/plugin import preview, binary ZIP export).
- [Softened Acyclic Nesting Bounds, Diamond DAG Memoization, and 6-Tier Thread/HITL Sync (Track B, 2026-12-02)](acyclic-nesting-dag-memo-20261202.md) widens synchronized composition bounds across `application-composition-limits-v1.json`, `fanout-hierarchy.schema.json`, Go Main (`MaxAgentTiers = 6`, `MaxPipelineDepth = 6`, `MaxOrdinaryGraphScopes = 4`, `MaxApplicationHops = 32`, `MaxEdgeTraversals = 64`, `MaxHierarchyTiers = 6`), Rust Runtime (`DEFAULT_MAX_DEPTH = 6`, `subagents::MAX_DEPTH = 4`, `MAX_AGENT_PATH_TIERS = 6`), Rust Worker (`MAX_NESTED_PIPELINE_CHECKPOINTS = 6`, `MAX_CHECKPOINT_THREAD_BYTES = 1024`), and Web (`MAX_AGENT_PATH_TIERS = 6` across live/reload/persisted/fan-out readers), keeps strict active-ancestor cycle refusal (`BoundCycle`), and implements diamond DAG memoization in Go (`composition.go`) and Rust (`AdmittedSubgraphCache` keyed on `(application_id, version_id, effective_grant_digest)` in `pipeline/composition.rs`, plus `admit_pipeline_version_once` in `materialization.rs`) so identical-grant branches share `Arc<AdmittedSavedPipeline>` without double-charging hops/bytes while differing narrowed grants stay isolated.
- [Worker & Sandbox Fault Logging, Typed Failure Propagation, and Saved Child Pipeline `Printer` Interrupts (PR 1A)](worker-sandbox-fault-logging-child-printer-20261202.md) registers 18 Worker/Sandbox static fault codes (`libs/go/faults/registry/worker.json`), wires safe structured `elitea_faults::fault!` logging across Worker DB/HTTP/DirectTool/RecoverableNode/Application/Graph and Sandbox prep/supervisor/Kubernetes paths, stops collapsing typed node/runtime errors to `agent.legacy`/`graph.node_execution_failed`, propagates `failureCode` + copyable `supportRef` into the Web UI (`RunStateDialog`, `TimeLineContinuedFailureSummary`, `RunStateNode`, `ErrorTrace`, `FailureReference`, `ApplicationAnswer` — outside PR 2B files), and propagates saved child pipeline `Printer` pauses (`ChildPrinterPauseData`, `PrinterPauseFamily`, `FanoutCardKind::PrinterPause`) across standalone nested pipelines and `Parallel` sibling branches (`3,390` worker lib tests, `1,958` runtime tests, `357` sandbox tests, `38` Web unit tests, `cargo clippy`/`deny`/`go test -race`/`tsc`/`oxlint` green).
- [Point 5 ETL acceptance on Compose and Kubernetes (2026-12-01)](point5-etl-acceptance-20261201.md) closes Point 5 §6 evidence at `origin/main` `1becef1b0`: records `p5main` Compose §4.1 preflight (`50/50`), §4.4 cross-project concurrent isolation (`conc-p1` Project `2` `8004e45c2781e79916e62acc2b7126a5` || `conc-p2` Project `120` `7a64ca8f5f4610d6ba4ccf8d39430967`, `403`/`404` negative authz), and §4.2 `6/6` crash matrix (`ETL-SUPERVISOR-MAP`, `ETL-MAIN-MIDRUN`, `ETL-NATS-MIDRUN`, `ETL-WORKER-DB-LOAD`, `ETL-HTTP-UNKNOWN-CLASS-C`, `ETL-HITL-PARKED-RESTART`), plus `p5k8s` Kubernetes §4.3 `K8S-NETPOL` (3-namespace Calico probe matrix + `gvisor`), `K8S-HAPPY`, `K8S-WORKER-KILL`, and `K8S-NODE-DRAIN` with exact PG 18 / MySQL 8.4 / artifact / mock / chat oracles and honest follow-ups (`K8S-F1`..`K8S-F4`, `compose_answer`, and composer `"To completion"` toggle).
- [Enforce `PIPELINE_RECURSION_LIMIT = 100` across Root, Saved-Child, and Parallel Pipelines (2026-12-01)](pipeline-recursion-limit-20261201.md) ensures ADK-Rust 2.3.0 `ExecutionConfig::new` default (`50`) does not override `PIPELINE_RECURSION_LIMIT = 100` across root `EliteaGraphAgent` runs, saved child pipelines (`execute_pipeline_subgraph` replacing `SubgraphNode`), and `Parallel` branches, unblocking 60–64 batch ETL warehouse loader loops (~87–95 steps) while preserving channel isolation, HITL/static/printer pause bridging, and hard failure at step 101.
- [Shaping unquoted YAML `missing: null` parity (2026-12-01)](shaping-missing-null-yaml-20261201.md) aligns `apps/elitea-web` shaping admission and settings dropdowns (`AggregateGrouping`, `AggregateOperations`, `SplitRetentionFields`) with Worker `MissingPolicy::deserialize` (`data_shaping.rs:195-200`) via `extensionMissingPolicy` so unquoted YAML `missing: null` (parsed by `js-yaml` as JS `null`) is admitted at save time and displayed as `'null'` rather than `'error'`, while keeping `NullPolicy`, `missing_list`, and `null_list` strictly string-enumerated.
- [Nested Saved Pipelines with Code via `execution_saved_child_scopes` (2026-12-01)](nested-saved-code-scopes-20261201.md) lifts `pipeline.saved_code.nested` on the scoped execution path (keeping `PIPELINE_SAVED_CODE_NESTED` emitted only by `refuse_unscoped_saved_code` for legacy unscoped continuations and keeping `graph.fanout.code_below_root` refused): enforces Go Main M1 parent-member gate on `RegisterSavedChild`, M2 transient error preservation on `readRegisteredSavedChildUnderOriginalAccess`, and `RootSavedCodePolicy` routing for both `"null"` and `scope.Reference`; implements Rust Worker W1–W9 (`unowned_code_node_ids`, minimal-privilege 6-purpose `SavedChildHttpOwner`, longest `member_path` matching, fan-out member masking, `root_source_identity`, `registered_provider`-only propagation in `for_saved_code_use`, pre-visit retry/classification on `resolve_saved_child_scope_for_code`, descendant `saved_code_languages`, depth-agnostic `walk_child_frontier`, and fail-closed `bind_code_node`), proved by Go unit + PG 18 parent-chained S1 -> S2 tests and Rust unit + PG 18 worker-kill recovery tests for direct depth-2, ETL Map, and ETL Parallel shapes.
- [Direct `type: toolkit` nodes as fixed `Parallel` branches (PR 3)](parallel-toolkit-branch-20261201.md) admits `type: toolkit` as fixed `Parallel` branches ONLY across the shared contract (`pipeline-fanout-child-families-v1.json`), Go Main (`pipelinelimits`), Rust Worker (`parallel_compiler.rs`, `direct_tool.rs`, `node_settings_definition.rs`), and Web (`graphExtensions.types.ts`, `graphParallelAdmission.helpers.ts`, `nodeSettings.helpers.ts`, `ParallelBranches.tsx`), while keeping `Map` worker `type: toolkit` and all `type: mcp` fan-out children refused, enforcing visit-scoped recovery (`toolkit_child_visit`), C4 `node_errors` isolation, and sensitive-tool HITL pause/approve/reject.
- [Point 5 ETL live acceptance hardening (2026-11-30)](p5-etl-acceptance-hardening-20261130.md) fixes six issues surfaced by live `etl_job` acceptance on `p5etl`: canonicalizes `execution_jobs -> execution_claims` row-lock order (`FOR SHARE OF j,c...`) and replaces `CaptureFrozenSavedChildVersion`'s `FOR UPDATE` upgrade with `pg_advisory_xact_lock` so concurrent `RegisterSavedChildScope` never hits `SQLSTATE 40P01` AB-BA deadlocks; preserves `ErrUnavailable` for transient DB errors + emits safe `WARN` diagnostics on scope registration failure; fixes `project_code_receipt` multi-output `structured_output: true` `SizeLimit` multiplication; strips legacy `llm_settings.integration_uid`; skips `/toolkit_available_tools` reads for `type: 'application'` toolkits; replaces hardcoded `llm` fan-out member badges/empty modal panes with `parallel`/`map` metadata and status previews; and allows `project_pipeline_printer` to project `printer_pause` after a completed LLM node (`ProjectionState::Complete(_)`).
- [DB Action node in Parallel and Map fan-out children (5e-4)](db-action-fanout-children-20261130.md) admits `type: db` inside `Parallel` branches, `Map` workers, saved child pipelines (`gold_build.yaml` -> `load_postgres.yaml` / `load_mysql.yaml`, `bronze_ingest.yaml`), and durable Agent pipeline tools via `execution_saved_child_scopes` (`0152`, `SavedChildPurpose::NestedDb`, zero new SQL migrations); strips forged action snapshots before pre-secret capture and freezes/materializes saved-child `db_action_snapshot` strictly for `(resource_project_id, actor_id, application_id, version_id)`, propagates the shared per-execution 4-permit `DbConnectionLimits` semaphore & claim-fenced `d1:` `DbSessionJournal`, isolates child Class C `uncertain` writes (`CHILD_EFFECT_UNKNOWN_CODE`, 0 retries) while siblings complete, and lifts save-time and Web editor fan-out refusals.
- [DB Action node admitted (5e-3)](db-action-node-admitted-20261129.md) admits `type: db` end-to-end across shared contracts (`pipeline-node-admission-v1.json`, `pipeline-node-settings-v1.json`, `pipeline.db.{failed,timeout}`), `elitea-agent-runtime` (strict YAML schema, T-5E §3.5 limits, dialect-aware placeholder lexer & read-only enforcement, typed `.bind()` `DbActionSqlClient` over `5e-1` egress-guard + verified TLS, 4/exec & 32/worker connection semaphores), Rust Worker (compiler/bind/digest/frontier, claim-fenced `d1:` `DbSessionJournal`, bounded `<= 60 s` session-gone wait & `<marker_table>` reconciliation, `DB_RECEIPT_AUDIENCE` `DbActionCommittedProjector`, 5b `settings:` 120 s cap, typed fan-out refusal until 5e-4), Go Main (save-time DB schema/rule/mode/dialect checks & start/regenerate/continue `dbaction.FreezeSnapshot` wiring), and the Web pipeline editor (`DbNode`, `DbActionSettings`, `DbStatementsEditor`, `useListDbActionRuleNames` picker).
- [HTTP Request node in Parallel and Map fan-out children (5d-3)](http-action-fanout-children-20261129.md) admits `type: http` (`revision: 2`) inside `Parallel` branches, `Map` workers, saved child pipelines (`silver_batch.yaml` `enrich_fx` inside `silver_clean.yaml` Map), and durable Agent pipeline tools via `RegisterSavedChildScope` (`execution_saved_child_scopes`, `0152`, `SavedChildPurpose::NestedHttp`, extensible for `5e-4` `NestedDb`); binds child-scoped `scope_ref` + `effect_id` v3, isolates child Class C `uncertain` failures (`CHILD_EFFECT_UNKNOWN_CODE` stops only that child while siblings continue), enforces monotonic non-widening delegation and per-execution pool saturation (`<= 8`, 503 + `retry-after`), and lifts save-time and Web editor fan-out refusals.
- [HTTP Request node admitted (5d-2)](http-action-node-admitted-20261124.md) admits `type: http` (`revision: 2`) across `elitea-agent-runtime` (25/25 render vectors), Rust Worker (`ExecuteHTTPAction` gRPC client, durable `RecoverableNode` journal, 5b `settings:` with 30 s cap, class I/C recovery & `HTTP_RECEIPT_AUDIENCE` owner-proof projection, typed fan-out refusal until 5d-3), Go Main save-time admission & rule existence/enabled checks, and the Web pipeline editor (`HttpNode`, `HttpActionSettings`, `listHttpActionRuleNames` picker).
- [Fan-out child node settings and per-thread pending visit (5b-5, FU-071)](node-settings-fanout-children-20261124.md) lifts the `fanout_owned` admission refusal across Worker, Main, and Web for automatic-mode `settings:` in `Parallel` branches and `Map` workers/child pipelines (refusing escaping `error_transition` targets), isolates `node_errors`/`execute_once`/retry journals per `p1:`/`m1:` child thread, and lands migration `shared/0287` + Main per-`graph_thread` pending recovery visit support with cross-actor/cross-project authorization checks.
- [Pipeline UI Wave U3 per-node panels, extension cards, Create & List polish (2026-11-24)](pipeline-ui-u3-node-polish-20261124.md) integrates `AgentVersionSelect` and Basic/Advanced mapping splits across `AgentNode`/`BaseToolNode`/`LLMNode`, adds `AddOptionalParameterButton` and disconnected-MCP hints, aligns `NormalDecisionNode` (`Decision criteria`) and `nodeFieldInfo` tooltips across all core nodes, refines extension card summaries/compact `160px` heights/Basic-Advanced sections, moves `CreatePipeline` to a canvas-first workspace with admission checks, and polishes `PipelineListPanel` empty states.
- [HTTP action Main foundation (5d-1)](http-action-main-foundation-20261123.md) adds project HTTP action rules (migration `shared/0270`, admin API, Settings > HTTP actions UI), revision-2 rendering and start snapshots, invocation v3, the fenced effect ledger, `openapi` credential resolution with singleflight OAuth2 token fetching, dedicated 32/8 pool isolation, and the HTTPS-only egress-guarded `http.RoundTripper` transport (closes FU-073 and Main half of FU-072).

- [Frozen Cargo lookup](code-frozen-cargo-lookup-20261007.md) records lookup before acquisition, authority boundaries, generated contracts, and pending deployed cache acceptance.
- [Chat playback composer spinner fix 2026-11-24](chat-playback-composer-spinner-20261124.md) separates `isComposerLoading` from static read-only `isTestPlayback` / withdrawn-agent composer gates so `UploadProgressIndicator` no longer spins during restored `TERMINAL` playback or withdrawn chats.
- [Protocol capability negotiation and 3-hop delegation grant closure 2026-11-23](protocol-capabilities-and-closure-grants-20261123.md) adds bounded domain-named two-way capability negotiation on `ClaimCommandRequestV1`/`ClaimReceiptV1` with zero-deployment-order compatibility and fixes `workerdelegation.Resolver.closureGrants` to walk reachable saved-application/pipeline graph edges across ungranted intermediate hops.

- [Deployed Code on NATS](code-nats-deployed-acceptance-20261007.md) records current image boundaries, browser cases, retained failures, and open completion requirements.

- [Main merge continuation](main-integration-20261007.md) records the verified handoff, complete listener reruns, and pending current-image and NATS/Code acceptance.
- [Runtime-crate log visibility 2026-10-09](runtime-crate-log-visibility-20261009.md) makes `ELITEA_RUST_LOG`/`ELITEA_RUST_TRACE` cover `elitea_agent_runtime` as well as the Worker crate (its events were dropped since ADR-0027), names runtime spans in failure diagnostics, stops logging a profile-authored settings key, and proves with child-process capture tests that representative runtime paths log no data values; a manifest guard keeps future hosted crates visible.
- [Helm Code owner-recovery guard 2026-10-09](helm-code-owner-recovery-guard-20261009.md) refuses to render `worker.runtime.agentNodeRecovery=true` with `sandboxRuntimes` unless `main.runtime.codeOwnerRecovery` is enabled with a supervisor for every runtime audience (otherwise every Code node fails at Main admission as `INTERNAL`); proved by `render-worker-node-recovery.sh` and `render-worker-sandbox.sh` with mutation proof; records why there is no Worker startup refusal and defers the readable failure kind to G-ADV-01.
- [Helm Worker node-recovery key 2026-10-09](helm-worker-node-recovery-20261009.md) closes G-WORKER-01: `worker.runtime.agentNodeRecovery` refuses non-boolean values and is proved by `task helm:worker-node-recovery`; the default stays false because the key also turns on model-step resume, which D1/TG-12 keep closed on Kubernetes.
- [LLM gateway master key and routing CEL cap 2026-10-09](gateway-master-key-routing-cap-20261009.md) makes the gateway refuse to start without `SECRETS_MASTER_KEY` (elitea-main's rule and opt-out), requires the chart's gateway Secret reference with a render test (`task helm:gateway-master-key`), gives the load-time routing compiler its own 8 KiB CEL cap with limit and limit+1 tests, and notes F15 (rehearsal migration numbering, ops only).
- [Helm master-key render test 2026-10-09](helm-master-key-render-test-20261009.md) makes `render-main-master-key.sh` declare the network-policy decision #1176 requires, so its 9 checks reach the master-key logic again; registers it as `task helm:main-master-key`, with mutation proof.
- [Dependency advisories 2026-10-08](dependency-advisories-20261008.md) raises the Go standard-library floor to go1.25.13/go1.26.6, updates h2 and chacha20, and proves the MySQL TLS guard that keeps the rsa (RUSTSEC-2023-0071) path unreachable.
- [Go 1.26 toolchain for the go.work modules](go-1-26-toolchain-20261009.md) moves every go.work module, its builder images and CI to Go 1.26 with a go1.26.9 floor, takes x/net v0.60.0 and x/crypto v0.57.0, drops `x/crypto/ssh` from the advisory guard, and records govulncheck before and after.

- [Recovery guarantees inventory](recovery-guarantees-inventory-20261008.md) records the platform recovery matrix baseline, evidence ruling and ranked gap backlog.
- [Effectful direct tool nodes](direct-tool-effects-20261008.md) runs effectful toolkit/MCP direct nodes behind the fenced node-recovery journal: never dispatched twice, block/skip stop the pipeline.

- [Sandbox phase deadlines](sandbox-phase-deadlines-20261002.md) separates durable readiness and execution clocks and records rolling compatibility and Docker/Kubernetes browser acceptance.

- [Main integration and PR 883 release preparation](main-integration-20261001.md) records conflict resolution, migration identities, fresh CI repairs, and preserved Point 5 work.

- `document-memory-library-assessment-20260923.md` assesses native document engines, Xberg extraction, and YantrikDB memory against pinned sources.

- `nested-pipeline-checkpoint-scope-20260923.md` maps admitted child checkpoint threads and claim-fenced recovery.

- `customer-workflow-migration-20260923.md` maps customer workflow requirements, reuse candidates, and separate acceptance plans.

- [Main egress guard hardening](egress-guard-hardening-20261008.md) records the hardened Main SSRF guard, its callers, operator upgrade notes (CGNAT, webhook redirects, no proxy), recovery rows, and browser refusal evidence.

- `../testing-gaps.md` records accepted progression decisions, verification debt, observed warnings, and separate implementation gaps.
- `../remaining-gates.md` records the continuation order after the latest main sync.
- `point3-audit-20260913.md` records point 3 progression acceptance and separate verification debt.
- `internal-mcp-restricted-chat-acceptance.md` records successful project admission, eleven operation refusals, and temporary access cleanup.
- `point3-delivery-reconciliation.md` records verified delivery of the remaining point 3 worktree changes.
- `nested-internal-mcp-materialization.md` maps child-tool credential resolution and deployment configuration.
- `builtin-runtime-modules.md` records the separate pre-indexing module gate and excludes Swarm.
- `instruction-authority-main.md` maps immutable instruction admission and the shared wire contract.
- `instruction-authority.md` maps Rust activation, scoped recovery, provider projection, and checkpoint ordering.
- `model-context-budget.md` maps authorized model limits, combined budgets, provider request checks, and pending UI integration.
- `internal-mcp-draft-default-model.md` records deployed drafting, selected-version behavior, and deliberate validation failures.
- `internal-mcp-copied-skill-acceptance.md` records exact copied-skill binding and Rust runtime consumption.
- `credential-browser-acceptance-20260914.md` records credential creation and rotation through chat and Toolkit Test.
- `toolkit-request-recovery.md` records recovery before the browser receives an execution ID.
- `external-mcp-fresh-browser-20260913.md` records independent PAT-client acceptance and its boundaries.
- `external-mcp-elicitation-deferred.md` records the explicitly deferred approval exchange.
- `main-sync-20260909.md` records conflict resolutions, regenerated contracts, and merge verification.
- `pr-883-ci-repair.md` records post-merge CI failures, focused repairs, and local verification limits.
- `main-sync-20260908.md` records the main integration and rehearsal cutover gate.
- `toolkit-test.md` records required toolkit Test parity under `TKTEST-RUST-01`.
- `toolkit-discovery.md` separates standalone discovery command parity from existing Rust runtime tool binding.
- `toolkit-discovery-main.md` maps Main admission, dispatch, result acceptance, and discovery schema reuse.
- `toolkit-result-artifacts.md` records immutable discovery output storage and its verification boundary.
- `toolkit-test-context.md` maps Test runtime context, delegated authorization, and retry identity.
- `toolkit-test-authorization-ui.md` maps the active Test pane, authorization exchange, retry, and Skip.
- `delegated-test-token-references.md` records encrypted actor-scoped grants and the required storage boundary.
- `internal-mcp-drafting.md` maps existing drafting services and their internal MCP adapters.
- `chat-internal-mcp-acceptance.md` defines chat-driven creation, updates, tool invocation, and persisted-result proof.
- `internal-mcp-application-filters.md` records application listing and pagination parity.
- `internal-mcp-skill-contracts.md` records skill version and mutation contracts.
- `internal-mcp-configuration-ids.md` records configuration selection across shared read paths.
- `internal-mcp-entity-discovery.md` maps entity discovery and actor-visible search options.
- `internal-mcp-chat-authority.md` records shared chat authorization and operation-level verification limits.
- `internal-mcp-default-secrets.md` records protected default-secret policy through existing platform configuration.
- `external-mcp-completion.md` records external schemas, terminal outcomes, and the remaining deployed proof.
- `toolkit-terminal-recovery.md` records direct-read terminal takeover and the open horizontal-recovery gates.
- `agent-runtime.md` maps language-neutral worker delivery and agent execution.
- `pipeline-nodes.md` maps every current Python pipeline node/edge branch and
  the capability-closed future explicit pipeline `parallel` node core.
- `../parallel-pipeline-node-design.md` defines the proposed Agent-only V1
  parallel node, chat-planner boundary, durability, interrupts, and test gates.
- `../map-reduce-pipeline-node-design.md` defines the separate data-driven map
  node, LangGraph `Send` semantics, reducers, durability, and test gates.
- `configuration-toolsets.md` maps saved configuration and toolkit families.
- `prebuilt-mcp.md` maps fixed catalogue-backed HTTP MCP execution.
- `internal-elitea-mcp.md` separates internal builder categories from external
  Elitea-as-MCP publishing. It maps the Main-owned applications, skills,
  toolkit, configuration, notification, project-context, and project-secret
  operations plus their deliberately closed live discovery and plaintext-secret gates.
- `external-elitea-mcp.md` maps opt-in project capabilities for external MCP
  clients and the durable direct execution path.
- `delegated-oauth-dcr.md` maps the shared UI, Main, and Rust ownership for
  delegated OAuth, DCR, token refresh, and durable authorization resume.
- `delegated-auth-expiry.md` maps active-run token rejection and direct-node recovery.
- `runtime-limits.md` separates event, request, loop, nesting, and session limits.
  It records the fragment-count fix and the remaining long-running execution gates.
- `indexing.md` maps indexing behavior and its later Rust capability.

Maintained Rust runtime ownership registry:

- `src/agents/{native_runtime,assembly,ordinary,pipeline,session,events,sensitive_tools,direct_hitl,internal_tools}.rs`: strict
  frozen-kind routing plus direct
  saved-agent and ad-hoc `LlmAgent` admission, common injected
  `SessionService`/Runner composition, request-independent definition lineage,
  seed-once frozen history, browser event projection, runtime-policy-bound
  sensitive-tool pauses and worker-side exact resolution of Main-authorized
  decisions against raw persisted calls. The ordinary assembler accepts one
  exact continuation before PAT redemption and requires a restorable session.
  Root output-limit continuation keeps the original response identity, restores
  the exact ADK session, and receives its model snapshot from the selected
  dummy/model participant. The event projector removes bounded overlap and
  repairs a missing alphabetic word separator consistently in stream and
  terminal output.
  Direct/ad-hoc regeneration is a separate admitted start mode: the exact
  claim-fenced session is deleted and recreated, then seeded from Main's
  pre-response history before the original question runs once. It never appends
  to the replaced assistant branch. Saved-pipeline regeneration remains a
  separate SessionService plus Checkpointer rewind slice.
  Approved reads replay through ADK `RunConfig`/`ToolExecutor`; denied calls
  produce a structured result under the original call ID without dispatching
  the real tool. Exact restart suffixes are recovered and the internal replay
  marker is removed before provider dispatch. A fresh direct agent whose
  complete frozen root tool set consists only of saved Applications uses
  ADK-native bounded parallel tool dispatch; mixed tool batches stay sequential.
  The same rule is applied recursively when a saved direct child owns only
  saved Applications. A bounded typed event bus forwards descendant ADK events
  into the parent stream; the projector extends an ordered
  `{name,call_id,sibling_ordinal}` path at every exact container invocation.
  Provider call ID remains invocation identity and ordinal remains presentation
  metadata, so repeated names and concurrently active nested leaves stay
  distinct for current UI grouping. Nested confirmations remain ordinary ADK
  session events under isolated branches. A complete decision set reconstructs
  the exact persisted parent-call chain, replays each admitted direct-agent tier
  through the original call IDs and rejoins the root model. Identical child and
  leaf call IDs under concurrent parents stay scoped by their owning invocation;
  missing siblings, broken parent links and a fourth agent tier fail closed.
  Delegated authorization uses the same decision tree: the persisted native
  confirmation classifies the guardrail, exact server authority is consumed as
  one bounded set, and parallel Authorize/Skip leaves resume without replanning.
  Skip preserves the original call ID and dispatches no real tool. Main's exact
  single-card authorization continuation now produces that existing versioned
  decision-list shape and the standalone Python worker forwards it unchanged;
  Main also admits and atomically consumes a bounded exact complete decision
  set. Independent partial-sibling resume and mixed-guardrail terminal
  aggregation remain closed.
  The runtime-owned `ask_user` internal tool is admitted explicitly rather
  than through a configured-tool snapshot. Direct agents, recursively saved
  direct agents and selected pipeline LLM nodes bind it through native ADK
  confirmation. Its normalized 1-4 question payload is stored on the ordinary
  session or graph interrupt, projected as `clarifying_question`, and an
  `answer` continuation supplies the SDK-compatible text result under the
  original provider call ID. The answer is never injected as a user turn and
  the fail-closed tool implementation is never dispatched. Main
  `agentexecution/{start,adhoc,continue}.go`, the current routes and
  `agent_chat.sql` now project the bounded selection and canonicalize object or
  string answers without changing the protobuf. Parallel saved-child
  clarifications retain separate hierarchy/checkpoint identities, require one
  atomic complete answer set, and replay each answer into its exact child call.
  Other internal tools remain
  separately gated.
  Approved effects and deployment registration remain closed. `native_runtime.rs` selects exactly one direct
  or pipeline assembler before either can redeem authority and keeps both
  completion owners behind the same lifecycle. The pipeline profile separately admits only
  frozen `agent_type=pipeline` applications, compiles their complete YAML before
  provider/state construction and retains the authorized state inputs for the
  graph assembler;
- `src/agents/application_tools.rs`: exact saved child application/version to a
  native child `LlmAgent` behind an ADK-compatible tool, bounded recursive
  assembly, model-visible delegation schema, nested sensitive-policy and
  delegated-authorization binding,
  typed descendant-event forwarding and the runtime-name-to-frozen-presentation
  join used by browser projection. The adapter exists because stock ADK
  `AgentTool` buffers child events and cannot expose an exact nested hierarchy.
  Recursive direct-agent confirmation resume uses the root `SessionService`
  transcript and an invocation-scoped replay tree rather than another child
  session or interrupt table. The same tree retains nested sensitive,
  delegated-auth and internal-tool catalogs. It routes exact Authorize/Skip or
  `ask_user` Answer decisions at each leaf, including parallel calls to the
  same saved child and when the root saved participant is invoked by a pipeline
  Agent node and bound to that graph checkpoint. `ordinary_tests.rs` owns the
  distinct hierarchy, complete-set admission, frozen-scope and no-replanning
  regression. Saved-pipeline Agent-node
  descendant streaming and checkpoint hierarchy are instead owned by `graph/application.rs`,
  `graph/node_events.rs` and the common event projector;
- `src/agents/context_management.rs`: disabled-first seam for SDK context
  settings and future ADK-native compaction through the durable session
  lineage, coordinated with graph checkpoints where applicable;
- `src/agents/graph/{agent,application,compiler,resume,hitl,llm,direct_tool,printer,router,decision,state_modifier,parallel,yaml}.rs`:
  stored-pipeline event identity, complete-document active-node compilation,
  latest-event/checkpoint decision binding and bounded YAML contracts. The
  explicit pipeline parallel-node files are a disconnected prototype that the
  proposed Agent-only V1 must replace before compiler binding. Direct Toolkit
  and remote MCP reads use
  native `ToolContext`; sensitive reads pause before dispatch, approval returns
  the ordinary result, and denial records the same-call blocked result plus the
  SDK-formatted terminal chat message before `goto END` without nulling typed
  outputs. A family-neutral delegated-auth signal preserves the SDK's
  compatibility-named `mcp_auth` card for both node kinds; remote MCP can rebuild
  with an exact-server claim-fetched token, while Skip nulls declared data state
  and stops at `END`. The configured OpenAPI family applies the same flow to an
  exact frozen API base URL. The delegated SharePoint family applies it to
  the exact frozen site URL and also turns a direct-node Graph 401 into the same
  typed interrupt.
  Printer uses a compiler-owned native `interrupt_after` checkpoint,
  publishes one bounded ordinary chat result, and resumes through the generated
  reset node on the next ordinary user message. Router evaluates bounded
  state-driven conditions and Decision runs a no-tool claim-bound model; both
  select only compiler-validated targets with an atomic ADK `goto`. Agent nodes
  map one task to an exact frozen saved participant; direct saved agents reuse
  the claim-bound child-agent assembly, stream their typed descendant events
  under an exact synthetic Application call and project their final response;
  saved pipelines compile as isolated native `SubgraphNode` values over the
  same claim-fenced Checkpointer. A nested dynamic HITL binds one public
  `interrupt_id` to a bounded exact descendant checkpoint chain, resumes every
  pending Agent-node checkpoint in order and keeps child thread/checkpoint IDs
  out of browser output. Sensitive confirmations inside a direct saved Agent
  remain the only public cards; an internal graph interrupt binds their exact
  ID set to the pending Agent node, while approve/reject/block reuses the same
  call-bound application replay coordinator. Delegated-auth cards use that same
  binding and coordinator; complete parallel Authorize/Skip or mixed
  sensitive/auth sets replay atomically, while incomplete authority dispatches
  nothing. Parallel nested leaves with the
  same provider call ID remain separated by invocation hierarchy. The current
  materializer supports one selected child
  pipeline level and fails closed if that child declares another Agent node.
  A pipeline LLM node uses native `require_tool_confirmation` and a bounded
  private replay envelope in the existing graph-interrupt/session binding to
  join the exact pending ADK tool turn to the outer checkpoint. Resume places
  the resolved envelope in one reserved graph-state channel. Approve returns
  the ordinary result; reject or
  Block With Comment supplies the shared `sensitive_tool_blocked` result under
  the original provider call ID without a new user turn or model replanning.
  `src/agents/pipeline_tests.rs` owns the no-dispatch, same-ID and provider-call
  count regression proof for that path. `src/agents/graph/node_events.rs`
  forwards native model/tool lifecycle events through one bounded
  invocation-local channel, strips provider request payloads, stamps the owning
  pipeline node for the UI and leaves graph state/checkpoints business-only.
  `src/agents/graph/routing_tests.rs` owns their current/legacy YAML, exact
  fallback, normalized-label and common-Runner proof. Remote effects, child
  variables, nested static Printer
  interrupts, incremental pipeline tool-progress chunks, approved-effect
  receipts, arbitrary static interrupts and production activation remain
  separate gates. Saved-pipeline child events and configured/sensitive HITL
  cards use the existing wrapper hierarchy; the sensitive continuation keeps
  the original call ID and executes no blocked provider tool;
- `src/toolkits/{snapshot,materialize,delegated_auth,mcp,invocation,policy}.rs`: frozen configured,
  MCP and application references, native family toolsets and generic bounded
  call policy/tracing. Configured materialization receives the same
  claim-scoped exact-resource delegated-token map as MCP and returns a merged
  authorization catalog to root, pipeline and recursively saved agents. Main
  keeps a custom or Provider Hub participant attached when this deployment has
  no actor-visible schema, but omits it from that execution snapshot with a
  structured data-free warning. Rust applies the same rule only to a frozen
  family that this binary does not implement. Invalid settings, permissions,
  credentials and supported-family dependencies still fail closed;
- `src/toolkits/families/openapi/{config,spec,client,tools}.rs`: bounded dynamic
  OpenAPI 3.x tool generation from an inline JSON/YAML document. This is not a
  static catalog: each admitted operation supplies its tool name, description,
  argument schema, method, path, parameter locations and body contract from the
  specification, while the toolkit instance supplies the exact base URL and
  authorization. The invocation client then serializes that operation's data
  according to the spec. Per-parameter `style`/`explode` and
  `allowReserved`-conditional RFC 3986 query serialization operate over a raw
  HTTP URI; API-key, invocation-scoped expiring client-credentials and
  delegated OAuth modes produce schema-complete guarded tools for native
  same-call pause/resume. Remote specifications, legacy auth
  objects, rich OAuth discovery/DCR, model-loop 401 re-authorization, non-JSON
  bodies and artifact/binary routing remain closed. Direct Toolkit nodes now
  preserve delegated 401 guards and exact-node resume; `delegated-auth-expiry.md`
  records the component proof and remaining deployed gates;
- `src/toolkits/families/sharepoint/{config,client,tools,reader,html}.rs` and
  `client/{content,onenote_ops}.rs`: delegated Azure token resolution and 22
  explicitly selected Microsoft Graph tools: lists, columns, list-item creation,
  metadata-only recursive file discovery, document and sharing-link reads as
  text, uploads, and the 14 OneNote tools. The client keeps all requests and
  provider pagination on the exact Graph v1.0 origin (a download or upload
  address Graph returns is followed only on an `https` `*.sharepoint.com` host),
  preserves SharePoint site/library path resolution, sends every change once
  without retry, and exposes schema-complete guarded tools for native same-call
  authorization. Empty selection, ACS/app-only auth (refused by name), picture
  description, page/sheet selection, rich discovery/DCR/refresh metadata and
  production egress remain closed. A mixed saved selection exposes only its
  selected supported tools;
- `src/transport/model_facade.rs`: provider-neutral model ownership over
  `openai_compatible_facade.rs` and `anthropic_facade.rs`, including frozen
  `model_project_id` authority;
- `src/transport/platform_client.rs`: claim-bound application/version lookup
  today and future artifact grants; `runtime_context.rs` owns the concrete
  private transport;
- `src/state/postgres_session.rs` plus Main migration
  `migrations/agentstate/0002_agent_sessions.sql`: bounded claim-fenced ADK
  conversation/session persistence for direct and graph Runners. Direct
  sensitive confirmations remain standard ADK events: Runner awaits persistence
  before yielding them to browser projection, so no duplicate pending-interrupt
  table is introduced;
- `src/protocol/control.rs::ClaimBoundSessionAuthority`: one-use session-writer
  grant minted only at `AUTHORIZED_NOW`, independently of output and settlement
  authority;
- `src/execution/agent_lease.rs` and `src/state/writer_lease.rs`: the supervised
  Main claim lease becomes a read-only state-writer guard. Main's accepted
  control receipt supplies the database-authored claim start used to order
  writer takeover in the separate state database;
- `src/state/postgres_checkpointer.rs` plus Main migration
  `migrations/agentstate/0001_agent_graph_checkpoints.sql`: graph-only frontier,
  node-state and interrupt persistence. Both adapters target the same separate
  PostgreSQL `agentstate` database under an isolated `elitea_runtime` schema,
  leaving legacy LangGraph tables in `public` unchanged. They implement
  distinct ADK contracts rather than duplicating transcript state. State writes
  check the supervised lease before locking and before commit, then retain a
  durable newer-writer fence. This does not claim an atomic transaction across
  Main and `agentstate`; cleanup-owner coverage remains a deployment gate;
- current native storage is seven runtime tables: two graph-checkpoint tables
  and five normalized session tables. `elitea_runtime.schema_migrations` is an
  eighth physical bookkeeping table, not session state. The four legacy
  LangGraph tables remain untouched. Future app/user/session-state
  consolidation is a measured storage optimization; parallel or nested HITL
  must use distinct session/checkpoint identities rather than new tables per
  pause scope;
- `src/config.rs` and `src/security.rs`: strict file-only
  `elitea.runtime-deploy.v1` admission, protocol-fixed transport limits,
  canonical private-plane endpoints, permission-bounded regular-file access,
  TLS 1.3 workload identity validation, exact Ed25519 command-key resolution
  and zeroizing spool secret ownership. The command bus's NATS mTLS files are
  read on every TLS handshake (`source-mapping/nats-command-delivery.md`);
- `src/{lib,main,bootstrap}.rs`, `src/transport/nats_jetstream.rs` and
  `src/execution/production.rs`: one capability-disabled executable production ownership
  path from validated trust into private control/output/content/runtime-context/
  model channels, the shared `agentstate` pool, the bound NATS JetStream consumer,
  output preflight, semantic delivery processor, direct/graph native assembler
  and stop-aware command delivery runtime. CLI `serve` preserves the shared
  `elitea.runtime-deploy.v1` file and separately requires a bounded mounted
  snapshot containing the runtime/admin `toolkit_security` dictionary. There
  is no missing-policy/default-policy branch. The multi-thread process owner
  installs SIGINT/SIGTERM before composition, emits data-free lifecycle/error
  fields and applies one global drain deadline. Capability registration,
  container/orchestrator snapshot projection and atomic policy refresh remain
  closed. An isolated Main, Redis, PostgreSQL, model facade and Rust-worker
  application/ad-hoc process proof now passes;
- `src/diagnostics.rs`, model adapters, state adapters and
  `src/execution/{agent_delivery_processor,agent_preparation,agent_coordinator,agent_invocation,invocation_supervisor,native_agent_lifecycle,output_delivery,command_delivery}.rs`:
  crate-scoped structured logs (since FU-299 a JSON-lines operator stream on
  stdout with registered fault codes; span timing to OTLP, or to stderr under
  `ELITEA_RUST_SPAN_TIMING=stderr` for performance evidence), standard OTLP
  export and authenticated lifecycle/assembly/tool correlation. Valid W3C `traceparent` values continue
  the upstream trace. Delivery, claim, preparation, ADK execution, model,
  session, checkpoint, output, settlement and retirement spans use allowlisted
  identity, phase, outcome and stable error-code fields only. The concrete
  agent delivery processor keeps one JetStream delivery owner (`+WPI`) alive through claim,
  output preflight, preparation, supervised native execution and retirement
  for both application and ad-hoc commands.
  `agent_invocation.rs` keeps authorization inputs boxed until its async frame
  is allocated, preserving the default thread-stack bound as runtime variants
  grow.
  Normal bootstrap must drain its command processing futures before closing the
  coordinator. The redacted panic hook retains only a sanitized source filename
  and line. Tokio-backed OTLP batching avoids exporter-thread reactor panics.
  The standalone proof also projects UI-shaped model configuration through
  Main and Bifrost. A selected `gpt-4o-mini` call reached the allowlisted OpenAI
  endpoint and returned unauthorized because the available shell value is not
  a valid provider key. Rust published `execution.failed`, retired the delivery
  and stayed at zero restarts. A credentialed OpenAI-compatible follow-up used
  the current local Elitea proxy. Execution
  `868af70730dc53444aeb27b7343f0f51` selected
  `eu.anthropic.claude-sonnet-4-6` with `openai_compatible=true`, streamed the
  unique provider marker, persisted the reply, retired the delivery, and left
  the worker and gateway at zero restarts. Gateway
  `internal/llmproxy/models.go` preserves the existing `open_ai` custom-base
  contract by selecting the per-key compatible provider for non-OpenAI
  origins; official OpenAI bases keep the native provider. Gateway
  `internal/account/account.go` normalizes one trailing `/v1` because Bifrost
  adds `/v1` itself, so user configuration can use either `/llm` or `/llm/v1`.
  `deploy/scripts/chat-smoke.py` treats the durable SSE `event:` name as
  terminal when a failure payload has no `data.type`.
  Backend retention, sampling, metrics and Kubernetes activation remain
  deployment-owned.

Maintained current-UI integration reference:

- Current UI
  `src/[fsd]/features/chat/lib/hooks/chat-button/useApplicationSubmenu.hooks.js`,
  `src/[fsd]/features/chat/ui/chat-button/{PlusChatButton,PlusChatSubmenu}.jsx`,
  and
  `src/[fsd]/features/chat/participants/lib/hooks/useAddNewParticipants.hooks.js`
  define existing-chat participant behavior. Replatform ownership is
  `processes/chat/model/usePlusMenuEntities.ts`,
  `widgets/chat/ui/chat-button/{PlusChatButton,PlusChatSubmenu}.tsx`,
  `widgets/chat-box/ui/hooks/useAddEntityParticipant.ts`, and `ChatBox.tsx`.
  Toolkit and MCP rows use persistent checked toggles. Agent and pipeline rows
  select and activate one catalog participant.
- Replatform Main ownership is
  `internal/api/v2/{configurations,toolkits}/handler.go`. It serves the current
  form contracts, preserves restored configuration admission, and supports
  toolkit tables with or without `owner_id`.
- Private-project rehearsal proved one OpenAPI tool call through the complete
  UI, Main, Redis, Rust, provider and persistence path. The same UI proved a
  toolkit participant DELETE and POST without closing the submenu. A later
  fresh tool response regenerated through `agent.regenerate.v1`, invoked the
  provider tool again and survived reload. The live UI retains the admitted
  request's question identity when replay frames carry `question_id: null`;
  explicit event identity always wins.
- New-conversation participant staging, current UI default-model assignment,
  generic OpenAPI additional headers, durable question identity for a
  replay-only late attach, and completed tool-accordion restoration remain
  explicit UI/protocol parity gaps.

Workspace-relative Python paths are included because the Python sources live in
independent repositories. The Rust targets all live in this package and are
repository-relative to `services/elitea-worker-rust/`.

The repository-level `.github/workflows/ci-rust.yml` gate covers this registry.
It runs locked quality, release, and PostgreSQL-backed test commands.

- [Main sync follow-up](main-sync-20260909-followup.md) records the second sync and shared migration boundary.

- [Toolkit request recovery](toolkit-request-recovery.md) records browser recovery before execution ID receipt and one-call evidence.
- [Deferred MCP elicitation](external-mcp-elicitation-deferred.md) records the later client approval option and its authority boundary.
- [Pipeline size bounds and HTTP snapshot scope](pipeline-size-bounds-http-snapshot-20261008.md) records one 512 KiB pipeline bound across Main and Worker, the non-HTTP snapshot scope, browser evidence and follow-ups.
- [Exclusive branches and ADK fan-in joins](exclusive-branch-fan-in-20261008.md) records why converging, looping and multi-`END` saved children lost their result, the compiler-level fix, root-graph verification, browser evidence and follow-ups.
- [Pipeline MCP authorization continuation](pipeline-mcp-authorization-continuation-20261008.md) records Skip/Authorize on a direct pipeline MCP node from Main's HITL wire shape, the sensitive-approval-then-authorization sequence, browser evidence and follow-ups.
- [Graph fan-out child lineage](graph-fanout-child-lineage-20261008.md) records frozen Parallel/Map child identity across executions, lease-loss control stops and event-driven cancellation (Point 5 C1).
- [Graph fan-out checkpoint efficiency](graph-fanout-checkpoint-efficiency-20261009.md) records at most 2 parent rows per activation visit, 2-transaction batched child preparation, identity-based parent appends, fan-out and checkpoint span fields, the unwired progress coalescer and LLM failure classifier in agent-runtime, PostgreSQL load numbers and browser evidence (Point 5 C2).
- [Container build local crate freshness](container-build-local-crate-freshness-20261008.md) records why Rust image builds recompile local crates under a locked shared target cache, the two-worktree build proof and the gate test.
- [Point 5 V2 contracts and designs](graph-point5-v2-contracts-20261008.md) links the fan-out V2 runtime design, the per-interrupt decision contract and schemas, the Map V1 rewrite, and the HTTP and database action designs.
- [Graph shaping SplitOut and Aggregate](graph-shaping-split-out-aggregate-20261008.md) records the Gate 5c first-tier nodes, budgets, replay proof and rehearsal browser evidence.
- [Pipeline terminal result](pipeline-terminal-result-20261008.md) records the runtime last-writer trace that selects a pipeline answer, its rendering, bounds, tests and browser evidence.
- [Governance body bounds](governance-body-bounds-20261008.md) records the 256 KiB governance body limit, 413 refusal, strict decode, and 8 KiB routing CEL cap.
- [Go module advisories](go-module-advisories-20261008.md) records the cel-go and klauspost/compress fixes, the deferred x/crypto fix (Go 1.26), and the guard against linking x/crypto/ssh and openpgp.
- [Admin Guardrails tool-map rows](admin-guardrails-tool-map-rows-20261009.md) records the Web fix that keeps added Guardrails toolkit rows, its page-level tests and browser evidence.
- [Per-interrupt decision ledger (Track M2)](execution-interrupts-ledger-20261008.md) records the execution interrupt ledger, its public decision API behind a default-off flag, the real-PostgreSQL race and authorization proofs, the reviews, and the deployed rehearsal evidence.
- [Conversation pin concurrency](conversation-pin-concurrency-20261009.md) records the Pin/Unpin/Delete lock-order fix for the intermittent 40P01 pin 500, the forced and stress PostgreSQL tests, browser evidence and recovery rows.
- [Numeric node ids and readable pipeline limits](pipeline-numeric-ids-readable-limits-20261008.md) records numeric-id support in Worker and Web, the Main save-time bound, typed readable limit refusals, browser evidence and follow-ups.
- [Pipeline create admission and readable runtime refusals](pipeline-create-admission-readable-refusals-20261009.md) records the create-path admission gap, Main's save-time node-type check and start-time named refusals (node type, unattached toolkit), the registered Worker deployment message, browser evidence and follow-ups.
- [Numeric normalization log test flake](numeric-normalization-log-test-flake-20261009.md) records the child-process log capture that makes the #1158 counts-only log test deterministic, with baseline and 20-run evidence.
- [Pipeline YAML round-trip contract](pipeline-yaml-roundtrip-contract-20261009.md) records the editor fix that keeps toolkit-node defaults serializable and never stores a refused document, with the load-path tests, before/after browser evidence on pipeline 165 and follow-ups.
- [Pipeline result correctness](pipeline-result-correctness-20261009.md) records follow-ups F4-F6 and F16: saved-child tool cards carry the child's result, the application PUT writes the application and its version in one transaction, and a refused flow write adds no canvas node, with tests, browser before/after evidence, recovery rows and follow-ups.
- [Post-merge verification of main 0def77b22](post-merge-verification-0def77b22-20261009.md) records the local suites and the real-model browser pass that verified the 2026-10-09 batch (#1144–#1173) on merged main, with follow-ups.
- [Go module advisories (x/text, x/net)](go-module-advisories-20261009.md) records the x/text fix in elitea-subapp-host and the x/net fix in elitea-llm-gateway, the real-PostgreSQL SCRAM proof, and the x/net fix deferred for the go.work modules until the Go 1.26 move.
- [Bounded YAML expansion, OpenAPI reference budget and path segments](untrusted-input-bounds-20261008.md) records the parse-time YAML budget, the OpenAPI `$ref` and response-walk budget, per-segment path validation, measurements and recovery rows.
- [Access hardening](access-hardening-20261008.md) records project-scoped reads and pins, unlock admission, the mandatory vault master key and the Web CSP and sanitiser, with tests and follow-ups.
- [Social feedback in the shared table](social-feedback-shared-table-20261009.md) records the fix for the 500 on the social feedback listing (shared `centry.social_feedbacks` with a project column instead of a missing tenant table), project-scoped listing with membership inside the SQL, the real-PostgreSQL tests, browser evidence, recovery rows and follow-ups.
- [Edge identity propagation](edge-identity-propagation-20261008.md) records the signed edge identity projection, edge strip and NetworkPolicy hardening, its tests and recovery rows.
- [Post-merge verification of main 1ab920dde](post-merge-verification-1ab920dde-20261009.md) records the local suites and the real-model browser pass for the second 2026-10-09 batch (#1174–#1178), the findings and the follow-ups.
- [MCP/toolkit picker paging and standalone discovery default](mcp-picker-paging-discovery-default-20261009.md) records the server-side `mcp`/`query` filter on the toolkit listing, per-section picker paging, discovery on by default in the standalone compose stacks with a readable message where it is off, real-PostgreSQL and browser evidence, and follow-ups.
- [Browser sessions refused on a standalone stack](browser-session-cookie-host-20261009.md) records why the post-merge `session_unknown` refusals on 1ab920dde were two local stacks sharing the `localhost` cookie host (not a Main regression), the opt-in `STANDALONE_HOST`, the real-PostgreSQL session journey test and browser evidence.
- [Pipeline nodes on an attached artifact toolkit](pipeline-artifact-toolkit-nodes-20261009.md) records why a root pipeline refused direct nodes on an artifact toolkit as "outside its frozen scope" (the claim was never lent to the family), the fix, the journal and real-PostgreSQL proofs, browser evidence and the nested-position follow-ups.
- [GitHub effects and the rest of the artifact tools](github-artifact-tools-20261013.md) records the 17 GitHub tools and 6 artifact tools added on 2026-10-13 (37 of 44 and 10 of 16 served): their answers, the failure sentence per cause, effect classification, the places the port differs from the pinned SDK on purpose, and the gaps (`generic_github_api_call`, the log archive, live proof).
- [Post-merge verification of main c0f2e5f9b](post-merge-verification-c0f2e5f9b-20261009.md) records the local suites, including secured NATS on Go 1.26.9, and the browser pass for the third 2026-10-09 batch (#1179–#1186).
- [Post-merge verification of main dd0bbc170](post-merge-verification-dd0bbc170-20261016.md) records the suites, image identities and real-browser pass for #1084 on merged main, including the FU-226 baseline (nested sensitive-tool approval loses its typed refusal).
- [Main hardening residuals](main-hardening-residuals-20261009.md) records the save-time YAML expansion budget shared with the Worker (SEC-11), the legacy edge-auth route without an identity projection (SEC-12), suspension in the shared membership predicate (SEC-14) and per-entry private egress permits (SEC-10), with tests, measurements, recovery rows and browser evidence.
- [Toolkit connection check through the egress guard](toolkit-check-egress-20261009.md) records SEC-13: the toolkit "Test connection" probe dials through the egress guard with per-entry private permits from `ELITEA_TOOLKIT_CHECK_ALLOWLIST`, the removed `*`, the blocked-class, proxy, redirect and response-bound tests, operator notes and browser evidence.
- [Nested application continuation after a Worker restart](nested-application-restart-continuation-20261009.md) records why answering a second nested-agent card failed with "the nested application graph is invalid" after a Worker restart (per-process child invocation ids repeated across processes), the UUID child ids, the typed refusal for already-collided histories, the three-process real-PostgreSQL proof, recovery rows and browser evidence.
- [Session write self-deadlock behind a forwarded event](session-write-select-deadlock-20261009.md) records why a nested pipeline turn hung forever. A forwarded event persisted under a root-writer lock that a suspended child append held. The record covers the driven-stream fix in the four wrappers, the session lock-wait and idle bounds, and the real-PostgreSQL reproduction and bound tests. It also covers the recovery rows and the real-model browser evidence.
- [Graph typed state reducers](graph-typed-state-reducers-20261009.md) records the bounded `append`/`sum_int`/`merge` reducers on declared state (rehearsal-gated), the single node guard, the initial-checkpoint fix, the digest fold, the Web YAML-only notice and production refusal, the `agent-runtime` ownership (ADR-0027), real-PostgreSQL replacement and browser evidence, and follow-ups.
- [Split Out and Aggregate admitted by default; node-type admission parity](graph-shaping-admitted-20261012.md) records the deletion of every switch that gated the two shaping nodes (the Worker `graph-extensions-rehearsal` feature and `WORKER_REHEARSAL_FEATURES`, Main's `graph_extensions_rehearsal` tag, the Web `VITE_GRAPH_EXTENSIONS_REHEARSAL` argument), the shared admission contract `libs/proto/contracts/pipeline-node-admission-v1.json` asserted by Worker, Main and Web tests with the pending Wave 2a drift (`parallel`, `map`) compared exactly, the tests, the §3b binary check and the browser run with a real model on `elitea-shaping`.
- [Scoped application continuation always on](scoped-application-continuation-admitted-20261012.md) records the deletion of `SCOPED_APPLICATION_CONTINUATION_READY` and every parameter it fed (Point 5 Wave 2a-1, no flag), the one kept distinction (a conversation an older Worker left paused inside an application call resumes on the resolver that paused it), the nested ordinary Agent in a saved child pipeline, nested pipeline attachments and tool-invoked static continuation now enabled, the two defects the real-PostgreSQL proof found and fixed (idempotent routing-only event replay, turn stamp in the receipt frontier), tests, recovery rows and browser evidence on the production profile.
- [Approved sensitive calls run once, whatever their effect class](approved-effectful-hitl-20261019.md) records FU-226 and FU-236: the read-only gate on approved HITL calls is deleted; a durable dispatch marker precedes every approved effect (root replayed call, nested dispatch journal), a recorded outcome is served and an unrecorded dispatch is refused as `RECOVERY_REFUSED`; continuation model requests no longer carry ADK's confirmation notice.
- [ETL acceptance fixtures](etl-acceptance-fixtures-20261019.md) records the test-only fixtures for the final Point 5 ETL acceptance (FU-085): the seeded 14-column orders generator with an exact manifest and row-batch split, the measured artifact limits that set the batch design, TLS-only `warehouse-pg`/`warehouse-mysql` with the harness CA, the FX/webhook mock with its durable journal, the seven pipeline drafts with TODOs per unblocking item, the coverage table, the isolation guard, and the live TLS-only and two-dialect SQL proofs.
- [Web HITL approvals and sub-agent hierarchy parity](web-hitl-approvals-parity-20261016.md) records Track W: approval cards in `AnswerApprovals` below the thinking view with one accordion per spawning instance labelled by `computeBreadcrumbs` (reference golden tests ported), per-card decisions within today's complete-set contract (persisted queue, quiet 409), merge by `interrupt_id`, parked runs not streaming, inline static-pause cards, the pause-batch window (FU-227), tests, recovery rows, listed visual differences and browser evidence.
- [Gateway provider refusal log](gateway-provider-refusal-log-20261019.md) records the fixed-field WARN line the gateway writes when a provider refuses a request: status, origin, the provider type, code and parameter path (each reduced to a short token), provider and model, and never the message or body. It also covers the tests and the scoped-stack evidence that the 403 after a decision came from an upstream edge.
- [Gateway provider bodies leave as compact JSON](gateway-compact-provider-bodies-20261028.md) records why every run with an enabled project context was refused 403 by the edge in front of the shared model endpoint. bifrost v1.7.15 sent indented bodies, and the edge refuses indented bodies that carry markup such as the Worker's active-instruction block. It covers the captured-request bisect, the compact provider-body encoder, tests, the live before/after against the real upstream, the blocked browser proof and follow-ups.
- [A lost sandbox runtime is re-run, a user-code failure stays typed (FU-214)](code-runtime-lost-retry-20261016.md) records how the Docker and Kubernetes supervisors prove a lost runtime (`sandbox.runtime_lost`) apart from the runner's own failure, the bounded platform re-run of effect-free Code as a new ordinal node attempt (2 re-runs, 15 min), Main's admission of those attempts, the review fixes, tests, recovery rows and deployed evidence.
- [Composition bound violations are refused, never dropped (FU-244, FU-243)](composition-bound-refusals-20261023.md) records the typed `application.composition_bound` cause and the registered `APPLICATION_COMPOSITION_INVALID` terminal for a cycle, tier, depth, scope, hop or byte bound and a pause a pipeline root cannot continue; Main's attach, pipeline-save and run-start checks over the shared composition contract; the named degrade of unbuildable attachments on pipeline roots; the Web attach refusal; tests, measurements, recovery rows and browser evidence.
- [Fixed Parallel admitted: per-interrupt decisions, park and wake (Point 5 Wave 2a-2)](fanout-parallel-admitted-20261027.md) records the admitted fixed Parallel node: per-interrupt cards from several branches answered in any order and tab, the park terminal and the claim-fenced `fanout_wake` continuation, typed refusals for the four follow-ups (FU-246 saved Agent pause, FU-247 inline LLM branch, FU-248 effectful direct node in a saved child, FU-249 Parallel in a saved child pipeline), the crash-mid-wake recovery (lost wake re-enters its park, carried receipts, the ledger serving a model-checkpoint reclaim), tests, measurements, recovery rows and browser evidence.
- [Inline LLM nodes as fixed Parallel branches (Point 5 FU-247)](fanout-inline-llm-branches-20261028.md) records inline `llm` branches of a fixed Parallel: the kind allow-list at save, start and assembly, the branch's input frozen once at activation (bounded, private reserved key), its own checkpoint family, per-branch cards on the 2a-2 ledger, crash classes (mid-model R, read-only tool I, effectful tool typed may-have-started), tests, recovery rows and browser evidence including a Worker kill inside a resumed inline branch.
- [A saved Agent Parallel branch pauses with its own card (Point 5 FU-246)](fanout-agent-branch-pause-20261028.md) records a saved Agent member's own `ask_user` / sensitive-tool pause as a ledger card: the card built where the confirmation is born, carried in the Agent node's interrupt (byte-stable), one pause authority in the projector, and the decision bound to the forwarded confirmation in the root session and installed in the member scope's nested decision registry; live, wake and crash-mid-model PG proofs; browser blocked by the stack's provider refusing saved-Agent calls.
- [A fixed Parallel inside a saved child pipeline (Point 5 FU-249)](fanout-parallel-in-child-pipeline-20261029.md) lets a saved pipeline reached through pipeline Agent nodes hold a Parallel: its parent rows append through the child's checkpoint chain with the activation stamp, the park is the run's park, a wake re-enters the child without re-sending its task, a wake lost inside the child resumes (recovery admits an Agent node only for a Main-frozen saved pipeline parked in a Parallel occurrence), a restore never re-raises a decided card, and a fresh turn never sees an earlier turn's child rows. Tool path and nested fan-out stay refused. Real-PG and browser proof (park, wake, reload, Worker killed mid-wake).
- [FU-249 follow-up: a failed branch in a child-pipeline wake, and the editor test chat refusal](fanout-child-failed-branch-and-test-chat-refusal-20261029.md): the reported live loss of an open card when a branch fails during a nested wake does not reproduce (Worker frames, the original run's replayed frames, and a live repro all keep it), so it is pinned by a real-PG test and a real-frame Web test; conversation create, participant add and settings now answer a composition refusal with its code, so the pipeline editor's test chat shows Main's named text. Browser proof on fanpar.
- [Post-merge review fixes for #1508, #1511 and #1524 (Point 5 Wave 2a-2, PM-1..PM-6, PM-10)](fanout-postmerge-review-20261029.md) records the saved Agent member's approved call in flight at a crash (C → F), recovery of a Parallel two Agent-node levels down with the assembly-time walk against the frozen definitions and its typed refusals, the registered `RECOVERY_FRONTIER_UNSUPPORTED` terminal, the typed inline-branch resource bound, Main counting inline branches against the checkpoint paths, inline branches streaming under their member tier with every tier restored on reload, and the live-decision test race.
- [Effectful direct nodes in saved child pipelines (Point 5 FU-248)](child-effectful-direct-nodes-20261030.md) lends the run's fenced node-attempt journals to direct toolkit/MCP nodes of saved children (Agent node and fixed Parallel member, branch-family journals), scopes the journal identity by the Agent node's visit, lets recovery accept an unowned direct node of the frozen child definition as its leaf, and fixes a re-entered child appending its task twice; journal outcomes committed R, started C → F, never dispatched I, proven by two-process real-PG tests at depth 1 and 2 with tool-call counts; browser evidence on fanpar.
- [A parked fan-out card survives the approval-rule upgrade (FU-268)](fanout-card-replay-approval-rule-20261030.md): a pipeline sensitive-tool card carries `approval_rule` in its bytes only when its pause recorded one, so a card raised by a Worker from before #1540 is raised again identically on a wake or restore after the upgrade and Main replays it; fixtures from the earlier Worker's own pause, a Worker card test, a Main real-PG replay test, browser proof across an upgrade on fanpar.
- [A continuation lost before its first root save ends typed (FU-265)](continuation-lost-before-root-save-20261030.md): the reclaim of a decided continuation lost before its first root save ends with the registered `RECOVERY_FRONTIER_UNSUPPORTED` (never Internal, nothing repeated); the Worker tolerates and strictly parses Main's future paused-writer marker and proves the paused row with one rule for the first attempt and the reclaim; ids-only refusal log; two-process real-PG proof; the re-run (R/C/I) is FU-269.
- [A decided continuation lost before its first root save re-runs (FU-269)](continuation-rerun-20261102.md): Main names the paused writer on the claim receipt (`ClaimReceiptV1.paused_writer`, stored on the job in the admitting transaction, no switch); the reclaim re-runs the continuation from the paused row behind its own owner-proven suffix (read-only view through the pause), so each call's journal decides R / C / I; the FU-265 meta key is removed; two-process real-PG crash matrix (depth 1–2, root direct node, HITL node), Main real-PG admission and claim tests.
- [An effectful direct node two levels below a fan-out member runs; a lost member wake never asks again (FU-264, FU-273)](member-child-depth2-journals-20261102.md): the branch family's node journals reach every saved-pipeline level below a member, and the member's inner Agent node projects under its tier live and on reload; a wake lost inside a member's approved call re-delivers the decision against the member's pause so the call's journal decides (C → F / I / R, never re-asked, ACKed only with the member's own settlement row); Main serializes wakes per response (E1); real-PG tests at depth 1 and 2, browser on fanpar.
- [Sign in from a fan-out delegated-auth card, by reference only (FU-250)](fanout-authorize-credential-20261103.md): the run's own user signs in from a member's `delegated_auth` card. The decision carries only an opaque grant reference, which Main validates for the full binding (project, run actor, toolkit, canonical resource) inside the Decide transaction (a refusal leaves the card byte-identical). Wake admission adds the references of DECIDED authorize cards. A Worker opts in on its claim (older Workers get retry-later), and the materializer redeems each grant under the live claim into `mcp_tokens` for its server only. Without its token, the branch ends typed `graph.fanout.credential_unavailable`. Older cards stay Skip-only and byte-identical. The frozen-membership residual is FU-277.
- [Map on the shared fan-out adapter, admitted (Point 5 Wave 2a-3, T-2A3)](fanout-map-admitted-20261104.md): a Map runs one child per source item on the fixed Parallel's adapter (State Modifier, saved Agent or LLM worker), keeps main's `m1:` child ids and v1 documents' meaning, adds On Error and Join landing through the declared reducer, shares the credential gate (M1), composes in saved child pipelines and beside a Parallel, and is admitted in every layer. Includes the per-test coverage of the deleted old Map scheduler and the recovery rows; browser evidence pending.
- [A parked fan-out reads as waiting for a person (FU-284)](fanout-park-waiting-20261106.md): one shared "waits for a person" set (`hitl_interrupt`, `hitl_interrupts`, `authorization_requests`, `fanout_parked_v1`) in every reader that asks it: a run-to-completion chain ends waiting instead of running its goal check beside open cards (also when the park's wake already took the response), a parked run is announced waiting, the hand-back outcome, the editor test run, "needs you" (tenant/0161 partial index) and fork see the park, the continue guards refuse it, and closed cards end it. Unattended approval and cancel are unchanged, with reasons. Browser pass on a standalone real-model stack.
- [Incremental root-session refresh (FU-287)](session-refresh-incremental-20261106.md): the Runner's refreshed model view reads only the rows after its cursor (ordinal-based, one short shared-lock transaction, no migration) through an optional hook in the vendored runner (unset = byte-identical runner); one full read when a new row could bring back a dropped one or the view passes the full read's bounds; the tail is bounded before decoding; a stored-totals fast path keeps appends cheap below the caps; SQL and Rust retirement rules are cross-checked by a generated-sequence property test, a NULL author/branch test and a whole-suite test-only cross-check. 64-item Map: 8.84 s to about 2 s at concurrency 8 (11.49 s to about 9 s at 1), 321 refreshes reading 322 rows with no fallback; long-chat appends 70 to 90% cheaper below the caps, +1 to 2% over them. Recovery rows R/I/F, no new L. Follow-ups FU-293, FU-294. Browser pass (long chat, 64-item Map) on a standalone real-model stack; the release binary holds no cross-check code.
- [A terminal frame Main refuses ends the run typed (FU-290)](refused-terminal-ends-typed-20261106.md): a refused terminal is replaced once by a canonical failure (Cancelled after a stop, else Internal); after a stop the pending terminal is replayed exactly instead of persisting a second one; a pending terminal an older binary spooled with a text this binary does not register is retired as a record and replaced (also on the no-stop checkpoint route); a refused canonical terminal is dead-lettered and never re-dispatched; unreachable routes keep named retained codes. Live proof on a disposable stack: a stranded run with Stop settled CANCELLED once, and a stranded chat without Stop settled with a readable failure after a reload. Follow-ups FU-295, FU-296, FU-297.
- [Main survives a PostgreSQL or NATS recovery (FU-275)](main-dependency-recovery-20261109.md): the runtime runner set is supervised (named runners, restart after a dependency failure that heals on its own, backoff 1–30 s that carries across restarts, permanent faults still end Main by name); the toolkit discovery housekeeping that used to end Main on the first database error backs off instead; readiness is 503 for the database and 200 `degraded` for NATS or a restarted runner, with one loss and one recovery line per outage; an unreadable workload session registry is a fail-closed refusal answered retryable on every Worker-facing RPC; compose restarts every long-running service. The in-flight model call still repeats from its checkpoint across a database restart (FU-302).
- [Upgrading a database the legacy runtime built (FU-279, FU-280)](legacy-db-upgrade-repairs-20261109.md): `migrate.Bootstrap` adds the five audit token and cost columns a legacy-built `centry.audit_events` lacks (a fixed list, catalog-probed, no lock when present), so shared 0206 and the rest migrate to head with no hand SQL; tenant 0164 gives legacy-built projects `elitea_tools.owner_id` (backfilled with the project), `env_vars`, `uuid`, `index_meta` and `social_likes`, fixing toolkit create, fork, import, export, attach-as-tool, the index pages and the liked filter there. The audit chain verifies over legacy rows; index history on legacy projects starts empty until a re-index.
- [Errors and logs a person can read: the core (FU-299)](readable-errors-core-20261110.md): one error registry (`libs/go/faults/registry/*.json`, 72 codes) for Go and Rust with generated constants and gates (well-formed, generated files current, no hand-made codes, no orphans, old-style codes frozen and only shrinking); one fault line per failure (sentence, code, action, ids, a server-generated support reference, a cause chain safe by type, a bounded and rate-limited stack for panics); Main's support reference is never taken from a client header; Worker stdout is JSON lines without span timing; FU-300's silent tool-list 503 and the 12 runtime runners' per-cycle spam are the worked cases. Browser pass on a disposable real-model stack. Follow-ups FU-303, FU-305, FU-306.
- [Code slots per Supervisor and deadline admission for Code (W3-1)](code-slots-deadline-admission-20261110.md): one slot per Code attempt per normalised Supervisor target (`sandbox_runtimes[].code_slots`, 1–1024, default 4, startup line per target, disagreeing profiles refused), taken before the first effect and held through preparation, backoff and observation; a fresh attempt is refused before any effect when the run has less than its Code timeout plus 90 s left (`runtime.code_deadline_insufficient`, operator code `pipeline.code.deadline_insufficient`, `cause: slot_wait` when the wait used the margin); a possibly started attempt is reconciled, never refused; `required_window` and `runtime.fanout_deadline_insufficient` registered for W3-2; `FanoutAgentCallsPipeline` registered (D5); a refused new kind falls back once to the older same-code kind for an older Main. Real-PG proofs (24 of 24) and a browser pass on a disposable real-model stack: one slot gives one `pipeline.code.slot_waited` line and no Supervisor Busy.
- [A Code node as a Map worker or Parallel branch (W3-2a)](code-fanout-children-20261110.md): Map and Parallel admit Code as a direct child (Router stays refused with its own text), one shared families contract (`pipeline-fanout-child-families-v1.json`) asserted by Worker, Main and Web; each Code child journals under its own visit-scoped child thread and names its fan-out owner scope on its Main visit, which Main resolves in the visit's transaction and fails closed (C1); fan-out deadline admission before freeze, first activation only (D3, Q2 sum, Q3 smallest slots); R1 task-local marker with `pipeline.code.nested_slot`; N3 re-check after preparation for fresh attempts only (C2); N1 member failure names the Code deadline. Worker replacement (R), Supervisor loss (I) and a platform-client item killed after dispatch (C with owner proof, typed `child_effect_unknown` F without it) proven on real PostgreSQL; per-child overhead p99 3.7–9.8 ms (budget 30 ms). §2.6 is FU-310 (exit work). Real-PG prefix 31 of 31 (PostgreSQL 17 and 18); browser evidence pending.
- [Code inside a saved pipeline, at the root and as a fan-out member (W3-2b)](saved-code-children-20261110.md): a saved pipeline with Code runs its Code when an Agent node of the root runs it, directly or as a Map worker or Parallel branch (Router inside admitted; the ETL `silver_partition` shape); each use names a saved-code-child owner scope that Main resolves in the visit's transaction against its freeze capture and the root's frozen source (reachability proved from the root, B1) and fails closed by stage; saved-child Code journals visit-scoped through the run's or member's family; the recovery walk stops at a saved child's Code leaf; Q2 admission counts a saved child's Code; `ContainsCode` deleted, `code_below_root` kept (FU-317), Code below a second saved pipeline refused `pipeline.saved_code.nested` (B4), and saved Code a continued unscoped conversation cannot own refused `pipeline.saved_code.unscoped` (review C2); with node recovery off a saved subgraph compiles as before (review C1). Q-b1 root gap proven on `36788446f` and closed. Worker kill (R), Supervisor loss (I), platform-client after dispatch (C) at the root and at depth 2 on real PostgreSQL; browser evidence pending.
- [A fan-out member's saved Agent calls a saved pipeline, durably (FU-291)](durable-pipeline-tool-20261111.md): a Map item or Parallel branch whose saved Agent calls a saved pipeline as a tool runs each call on a durable nested thread of the member (`<member>/<agent node>/pt1:<hash>`, at most 8 per member), admitted under the member's claim before its first effect and proved to the member's projector only by re-deriving it from the event's receipt (C1); the call batch is recorded `durable_delegation_pending` with its original event (C2: replay asks the model nothing), a finished nested pipeline answers its stored result and is never re-run (C3), an older Worker refuses the record typed (C4), store failures are retryable (C5); Code, Agent nodes or nested Agents in the pipeline tool are refused before the run with `graph.fanout.agent_tool_pipeline_unsupported`; a root Agent node's pipeline tool stays F (FU-323). Two-process kills (Map, Parallel): inside the nested LLM node, after it finished, inside its effectful and read-only tools (nested LLM nodes now recover as D2), inside a nested direct node with the lent journal; a superseded reclaim runs nothing (T2); eight items with four in flight (T4). Call 1025 of an Agent node's lineage store is a typed resource limit (FU-330 for the cap); the stored-response window is FU-329. Browser evidence pending.
- [A root saved-Agent node lost mid-run ends typed, not Internal (FU-291 D8 side fix)](root-saved-agent-frontier-typed-20261111.md): a reclaim that meets a root Agent node running a saved Agent (not a recovery frontier) ends with `RECOVERY_FRONTIER_UNSUPPORTED` and its own registered text (`runtime.recovery_frontier_agent_step`, older-Main fallback to the generic frontier text), one WARN line `pipeline.recovery.saved_agent_frontier` with ids and `support_ref`, 0 model calls; admission unchanged. Two-process real-PG proof seen failing (`Internal`) first. The resume is FU-323.
- [A root saved-Agent node resumes from its model checkpoint (FU-323a)](root-saved-agent-frontier-resume-20261111.md): a reclaim proves where a root Agent node's saved Agent stopped (call receipt + the Agent's model scope, bound into `recovery.v3` evidence) and re-enters only that call, once: mid model call R (stored request re-issued once), read-only tool I, Agent → Agent R, answered-before-receipt served; effectful or pipeline tool `RECOVERY_REFUSED`; unprovable states typed with an operator cause each. Transient inspect reads are retained (deadline-bounded, one line per window). STEP 0 seen failing on main. Browser evidence pending.
- [Per-node settings: State Modifier, Router, Split Out, Aggregate (5b-1 PR A)](node-settings-core-20261111.md): one `settings:` block per node from one contract (`pipeline-node-settings-v1.json`, 45 shared vectors run by the Worker, Main and the Web with the same refusal and text); `on_error` continue / error output records one registry-coded `node_errors` entry (schema `pipeline-node-error-entry.v1`, ≤ 1 KiB, 64 per run, the 65th fails typed) in the step's own update; always output data; run once per execution (a turn and its continuations); retry and timeout refused on these families (Code in PR B); `node_errors` declared only when a node continues (C3), exempt from the nested reducer refusal and never mapped across a nested pipeline (C4); a Router continues only with an explicit `default_output` (C5); the Web Settings section and error handle write only `settings.error_transition` (C6). Real-PG process replacement before and after a settled step and across a run-once loop; browser evidence pending.
- [A pipeline root delegates as an ordinary root; a refused graph node ends with Main's notice (FU-335)](pipeline-root-grant-ceiling-20261118.md): a pipeline root's delegation scope is its own attachments bounded by the run principal (`own(root) ∩ P`, ADR-0044 Amendment 1), as an ordinary root's, so the shape root → Agent node → saved agent → pipeline tool → MCP node and the Map shape run; an edge grant adds what the root lacks and never takes away what it holds (parity test against an ordinary root). A refused saved agent at an Agent node or Map member ends at start as #2235's pipeline node does: `AUTHORIZATION_FAILED` with Main's `delegation_refused` notice (`pipeline_node`, Review delegation); inside a saved pipeline offered as a tool it stays that tool's result. No new failure kind, frame or contract.
- [Pipeline UI: Graph Extensions & Parallel design-system controls + FU-286 (FU-283 Wave U1)](pipeline-ui-extension-controls-20261120.md): migrated all `graph-extensions/*` and `parallel/*` raw MUI `TextField`, native `<select>`, `Button`, and `Accordion` controls to `@/shared/ui` (`InputBase`, `SingleSelect`, `BaseBtn`, `BasicAccordion`) with `nodrag nopan nowheel` guards, and fixed FU-286 (`ExtensionChoice` rendering raw `pipelines.graphExtensions.values.` on empty choice); 65/65 targeted and 2,777/2,777 full pipelines unit tests pass plus all Web static gates; real-browser Chrome proof deferred to Wave U1 integration.
- [Pipeline UI grouped tool picker module (FU-283 Wave U1)](pipeline-ui-tool-picker-20261120.md): standalone strict-TypeScript `tool-picker` library (`lib/tool-picker/*` and `ui/tool-picker/*`) ported from `EliteaUI` `46d85cda7` with `EL-7085` disabled-agent tooltips and `EL-7516` misconfigured-toolkit warning banners, safe `noopener,noreferrer` links, 42 MSW-backed unit/component tests, and all Web static gates green.
- [Pipeline UI Wave U1: Add-node palette, empty canvas state, node field info & docs constants (FU-283)](pipeline-ui-palette-empty-state-20261120.md): ports `EliteaUI` `46d85cda7`'s responsive 1–2 col `NodeTypeSelector` card palette (all 14 compiler-admitted node types, verbatim + replatform descriptions, kebab-case testids), `"Node"` toolbar trigger, theme-aware `FlowEmptyState` with hidden `End` node while 0 user nodes exist, and typed `NodeFieldInfoConstants`/`NodeDocsConstants` (with replatform nodes and 5b-1 resilience settings); keeps form-only `CreatePipeline.tsx` / `PIPELINE_STARTER_TEMPLATE` intact until Wave U2's `PipelineEditorWorkspace`; real-browser Chrome proof deferred to Wave U1 integration.
- [Per-node settings: Code, retry on journal, timeout, FU-309, FU-347, FU-348, FU-351 (5b-1 PR B)](node-settings-code-20261120.md): admits all 8 `settings:` keys on Code across contract, Worker, Main (`ReadSavedCodeDeclaration` + `matchOriginalCodeDispatch`), and Web (`NodeSettings` + `CodeNode` + error handle); compiles Code settings into `NodeRecoveryPolicy` with `record_failure_within` (schema v4) and dedicated `NodeFailureClass::DeadlineInsufficient` (FU-309); clamps `timeout_ms` at `min(profile.timeout_seconds, ceil(timeout_ms/1000))` without compiled-profile fallback and enforces C1 (`AttemptTimeout` pure vs `UnknownExternalEffect` -> `Reconcile` on platform-client); emits bounded secret-redacted `agent_on_transitional_edge` for State Modifier with `transition` (FU-351); real-PG crash suite (10 Worker + 1 Main) including FU-348 saved-child recovery and FU-347 benches (128-node compile p99 3.07 ms, settings wrapper p99 2.67 us / 0.08 us delta); browser proof pending.
- [Pipeline UI Wave U2 non-intrusive building blocks & narrow-viewport overlap fix (FU-283)](pipeline-ui-u2-blocks-20261122.md): adds standalone `ui/node-card-v2/` (compact view-only `NodeCardView`, `< 0.6` zoom mini-card, admission badge + `error_output` handle slots), `ui/node-config-drawer/` (400px `NodeConfigDrawer`/`NodeConfigPanel`, Q2 disabled "Build with AI", Flow/YAML toggle, Q6 Advanced interrupt switches + `NodeSettings` + `tool-picker`/`nodeFieldInfo` slots), `ui/canvas-controls/` + `lib/duplicateNode.ts` (minimap/lock/arrange TB+LR/zoom/fit + pure node duplication), and fixes `< 1200px` narrow-viewport vertical stacking & breadcrumb truncation overlap in `ConfigurationTab`, `GeneralFormPanel`, `ChatPanel`, `ShellTopBar`, and `EditPipeline` without altering `>= 1200px` desktop baselines; 265/265 pipelines + ShellTopBar test files (2,908 tests) and all Web static gates green.
- [Pipeline UI Wave U2: EL-3734 RunStateDialog timeline grouping building blocks (FU-283)](pipeline-ui-u2-timeline-20261122.md): standalone non-intrusive `lib/run-state-timeline/*` and `ui/run-state-timeline/*` modules ported from `EliteaUI` `ec684f56b` (`#1585`) with nested-application/Map/Parallel/iteration grouping, `useTimeLineGroups`, `TimeLine`, `TimeLineGroupToggle`, `TimeLineExpandAllSwitch`, and safe React-rendered 5b-1 D12 `node_errors` (`"Failed · continued"` + support refs); 33 new unit/component tests and all Web static gates green; real-browser Chrome proof deferred to Wave U2 integration.
- [Pending-only root caller id, live graph refusal notices, and typed refusal copy (FU-359, FU-360)](fu359-fu360-refusal-notices-20261122.md): tracks `grants_enforced` explicitly on `DelegationPolicy` so pending-only grants keep `grants_enforced() == true` and `caller_id` for both pipeline and ordinary roots (FU-359); creates the in-flight assistant message on assembly-time `delegation_refused` frames so refused Agent and `#2235` saved-pipeline nodes show live before `execution.failed` (FU-360); classifies typed authorization/policy/validation refusals apart from runtime errors in chat (`ErrorTrace`, `ApplicationAnswer`), workspace (`TurnTranscript`), pipeline run pills (`useRunEvent`, `RunStateNode`), and `run_finished` notifications.
- [Effectful direct toolkit/MCP nodes in non-member pipeline tools (FU-358)](fu358-pipeline-tool-node-writer-20261122.md): lends a claim-fenced, call-scoped node-recovery journal (`PipelineToolJournalAuthority`) to saved pipelines called as tools of non-member agents across both `pipeline root -> Agent node -> pipeline tool` (`JournalRootFence::CheckpointRoot`) and `ordinary chat agent -> pipeline tool` (`JournalRootFence::SessionRoot`), with domain-separated `n1:` journal identities, strict call-thread/visit scoping, a 64-journal per-call cap, and root-takeover fencing on both opens and already-opened handles; proven by unit tests, two-process real-PostgreSQL 18 kill-in-flight tests (`1` call, `0` repeats), and `fuwave` live stack (`chat/888`, `chat/893`, `6` `n1:` journal threads).
- [Nested saved-agent attachments, agent memory, artifact, and memory toolkits (FU-353)](nested-agent-attachments-memory-20261122.md): enables nested saved Agents (and nested saved Pipelines for `artifact`/`memory`) to use bucket-pinned `artifact` toolkits (`ArtifactToolAuthority::with_pinned_bucket`, no Office/Web/Browser hosts), claim-bound `memory` toolkits (with admission-time `HiddenMemoryToolkits` defense-in-depth), caller-bounded `attachments` (`D1=A`, diamond-safe cache key, ad-hoc inherits from conversation), and server-authorized target-scoped `agent_memory` (`D2=A1`/`D3=A`/`D5=A`: bounded BFS reachability, retired/visibility checks, `Attended=false`, full-ancestor-chain `max(root, intermediates..., target)` tier cap, isolated `RecalledEntries`, reserved toolsets, version-skew safe with Main shipping before Worker).
- [SQL toolkit guarded TCP dial, TLS hostname separation, and egress guard (5e-0 + 5e-1, FU-078)](sql-guarded-dial-egress-20261123.md): vendors minimal `sqlx-postgres 0.9.0` (`new_without_env`, `connect_addr`) and `sqlx-mysql 0.9.0` (`connect_addr`) patches so TCP dials the egress-checked IP while TLS verifies `&options.host` (`PgSslMode::VerifyFull`, `MySqlSslMode::VerifyIdentity`) with zero ambient `PG*`/`PGSSL*` env reads; wires `elitea-egress-guard` (shared Go/Rust `classify_vectors.json`), `RunEgress` ledger recording, and fail-closed `ELITEA_DB_EGRESS_ALLOWLIST` (Worker config, Helm, compose) onto `toolkit-sql` across agent, guardrails, and direct-toolkit paths; verified by 17 `egress-guard`, 25 `sql_tests` (incl. real `rcgen`+`tokio-rustls` PG/MySQL handshakes, DNS rebinding, ledger recording, and child-process `PG*` env isolation), 11 `egress::tests::`, 8 Go `addrcheck`, 55 Worker tests, and 14/14 `render-worker.sh` assertions (offline temp chart copy) plus `cargo deny` and CI checks (live PG 18/MySQL 8 container spike deferred while Docker stacks are paused for EKG).
- [Per-node settings: LLM & direct toolkit/MCP tools, FU-343, and FU-067 (5b-2, 5b-3)](node-settings-llm-direct-tools-20261123.md): admits all 8 `settings:` keys on `llm`, `toolkit`, and `mcp` across contract, Worker, Main, and Web with 8 registered fault codes; propagates typed `model_gateway.*`/`anthropic_gateway.*` classes through `adk-graph` and journal restores without echoing provider text (`FU-343`); surfaces bounded `Retry-After` on `429`/`503` (capped at 300 s) with `SCHEMA_V5` journal codec, pre-first-visible-delta LLM retry, terminal-only `send_model_failure` (`FU-030`), and run-deadline clamping across root and saved child pipelines; gates direct-tool retry strictly on platform-classified `Toolkit && tool.is_read_only()` (never trusting MCP `readOnlyHint`), reconciles effectful/MCP timeouts and in-flight deadline expiries with `0` repeats, and binds `DirectToolCommittedProjector` (`FU-067`) under `DIRECT_TOOL_RECEIPT_AUDIENCE` separated from `CODE_RESULT_AUDIENCE`; 188 AR + 159 Worker + 94 Web + Main/Faults tests pass, with live PG/browser proof deferred.
- [Pipeline UI Wave U2 Part B: Workspace shell, canvas controls, full-screen YAML, state drawer & EL-3734 timeline (FU-283)](pipeline-ui-u2-workspace-shell-20261123.md): wires Wave U2 `CanvasControls` + persisted `CanvasMiniMap` (via `createStorage('local')`) + TB/LR layout, compiler-admitted `duplicateNode` canvas action (`FlowEditorContext.handleDuplicateNode` / `FlowEditorHandle.onDuplicateNode`, 128B ID clamp, rapid-call tracking, `disabled` guard), `EditorPanel` `Flow | YAML` toolbar, `YamlCodeEditor` live Copy YAML + debounce-flushing full-screen `BaseModal`, `StateDrawer` `rightOffset` docking + `tool_outcomes`/`last_tool_outcome` fixed rows, and EL-3734 `TimeLine` in `RunStateDialog` (scoped outer/nested `Before`/`After`, `#6883` outer-only `Final state`, step clamping, safe 5b-1 `node_errors`, legacy stepper exports removed); all Web static gates, Knip, upgrading-notes, `npm audit` (`0` high/critical), secret scan (`0` hits), and full pipelines Vitest (`271/271` files, `2,954` passed + `1` pre-existing `it.fails` #1930) pass.
- [Pipeline UI Wave U2 Part A: View-only node cards, 400px Node Config Drawer, grouped tool pickers, nodeFieldInfo/Docs, and NodeSettings integration (FU-283)](pipeline-ui-u2-node-panels-20261123.md): wires dual-mode `NodeCard` (`NodeCardView` view-only card + `< 0.6` zoom mini-card + admission status icon/tooltip + `NodeErrorOutputHandle` on canvas; Basic/Advanced `NodeConfigSection` + `NodeFieldHeading` + Q6 interrupts + 5b-1 `NodeSettings` inside `NodeConfigPanelContext`), mounts live 400px `FlowNodeConfigDrawer` (`NodeNameField`, `NodeDeprecationBanner`, bounded Flow\|YAML `useNodeYamlEditor`, Q2 disabled "Build with AI", admission-valid `duplicatePipelineNode`, Delete) in `FlowEditor.tsx`, and integrates `attachedOnly` grouped `ProjectToolkitsMultiPicker`/`ProjectAgentPicker`/`ProjectToolkitPicker` with read-only and prototype-key hardening; 273/273 pipelines Vitest files (`2,980 passed | 1 expected fail`) and all Web static + sample-brand gates green; browser proof deferred.
- [Pipeline UI Wave U3: Workspace shell, docking glue & on-demand resizable TestPanel (FU-283)](pipeline-ui-u3-test-shell-20261124.md): completes Wave U2 docking glue (`StateDrawer` + `FlowNodeConfigDrawer` + `CanvasMiniMap` non-overlapping offsets), converts `ChatPanel` to an on-demand resizable `TestPanel` closed by default and toggled by the `"Test Pipeline"` toolbar button with unsaved/flow-readiness tooltips and Run History/Clear/Close controls (preserving all `PipelineTestChat` ephemeral/Restore Test `#3000` behavior), reorders left config accordions (`General -> Tools -> Welcome -> Starters -> Triggers & schedules -> Advanced -> Information`) with auto-collapse on first node interaction, and aligns `EditPipeline` header bar ordering; 275/275 `features/pipelines` + 37/37 `pages/pipelines` Vitest files and all Web static gates green.
- [DB action rules Main foundation & Settings UI (T-5E 5e-2)](db-action-main-foundation-20261124.md): adds shared migration `0288_db_action_rules.sql` (`elitea_runtime.db_action_rules`, `db_action_rule_audit`, `models.db_action_rules.{manage,list}` grants + project overrides), project deprovisioning, `internal/application/dbaction` rule validation + start-time sealed snapshot (`elitea.runtime.db-action-snapshot.v1`, `PolicyDigest`/`BindingDigest` verification, Rust-aligned SQL host/port/control-char rules), `CurrentConfigurationsMaterializer` claimed-Worker password-only `sql` unsecreting with flat allowlist & start/child snapshot stripping, `internal/infra/egress` fail-closed `ELITEA_DB_EGRESS_ALLOWLIST` + `ValidateHostPort` + write-time `FOR SHARE` target-drift check + Helm `worker.dbEgressAllowlist` propagation (`14/14` `render-worker.sh`), `/api/v2/dbactions/prompt_lib/{projectID}/{rules,rules/{ruleID},rule-names}` (disable-only, redacted `rule-names`, OpenAPI + `api.gen.go` + Orval client), and `Settings > DB actions` Web UI (`DbActions.tsx`); closes `SEC-5E2-01`..`SEC-5E2-05`, `BUG-5E2-01`, `CODE-5E2-01`..`CODE-5E2-03`; Go `-race` suites, `golangci-lint`, `govulncheck` (`0` called), Web `vitest` (`67/67`), `typecheck`, `oxlint --deny-warnings`, `theme-gate`, all static gates, `p5e2v` live disposable stack + real-browser acceptance (`50/50`), and Linux CI Settings visual baselines green.
- [Web Run View Re-render Storm & Chat SSE/Markdown Bottlenecks (2026-12-02)](web-perf-runview-chat-20261202.md) eliminates O(N^2) Run View canvas re-renders (`useRunEvent` `applyPerformingNodeId` reference preservation + `parseRunEvent` update guard, dropping unused `useNodes()` in `CustomEdge`, and targeted primitive `useStore` selectors in `DecisionOutputs`/`CustomHandle`), lazy-mounts `ToolModal` via `React.lazy` in `ActionView` with `open`-gated `toolPayloadText` and memoized `ActionRow` `convertJsonToString` in `ApplicationAnswerThinking` (splitting `CodeMirrorEditor` `402K` out of the chat chunk), coalesces SSE deltas per `requestAnimationFrame` in `useChatStreamBatch`/`useChatStreamTransport` with synchronous flush on terminal/pause/failure boundaries, and adds singleton `marked.Renderer`s (`DefaultMarkdown`) plus fence-aware completed-block memoization (`splitStreamingMarkdown` + `Markdown`) while preserving DOMPurify XSS sanitization across all blocks.
- [Go Main Quadratic Persistence & SSE Auth/DB Bottlenecks (PR 2A, 2026-12-02)](main-perf-quadratic-sse-20261202.md) replaces `agent_trace` full row-by-row updates/upserts with diff + `UNNEST` batching (`0` writes on unchanged rows, `1` `RecordToolCalls` batch for changed tool calls), gates `node_events` `ranked_progress` prune CTE on count/byte caps or `seq % 64 == 0`, time-gates SSE `reauthorize()` to the 2s revocation window while folding `Replay` bounds + fetch into one SQL statement, bounds `mcp/catalog` toolkit discovery to `8` concurrent `errgroup` workers in deterministic order, and caches positive `ApplicationsRepo` schema probes via `atomic.Bool`/`sync.Map` with narrow lateral projection.
- [LLM Gateway `FU-303` & Go Sidecars Fault / OpenTelemetry Observability Wiring (2026-12-02)](gateway-sidecar-observability-20261202.md) completes `FU-303` by wiring `libs/go/observability` (`OTel` tracer init/flush + W3C propagation) and `libs/go/faults` (`logx.Wrap`, `grpcrecover`, `faults.Panic`, `support_ref`) across `elitea-llm-gateway`, `elitea-subapp-host`, and `elitea-egress-proxy`, propagating `x-elitea-support-ref` and trace context across mTLS gRPC calls with fail-closed sanitization, and replacing blank `provider` / `reason` / `error_code` refusal fields with typed gateway constants (`internal/gatewaycodes`) across policy, guardrail, egress, credential, and gRPC boundaries without modifying `libs/go/faults/registry/*.json`.
- [Go Main fault logging, support-ref/OTel propagation & core HTTP error normalization (PR 1B)](main-fault-logging-tracing-20261202.md): registers 52 Go Main fault codes in `libs/go/faults/registry/main.json` (`worker.json` and `runtime.json` untouched; `codes_gen.go` and `docs/errors/README.md` regenerated), wires `faults.Log` with safe redacted fields across `runtimegrpc/output/server.go`, `application/output/runtime_failure.go`, `httpaction/service.go`, `agentexecution/*`, and `llmproxy/*`, propagates server-minted `x-elitea-support-ref` (rejecting client-forged headers and control bytes) and W3C OTel `traceparent` across `llmproxy` outbound gRPC calls and `output/server.go` streams, sweeps core non-streaming `api/v2` HTTP handlers onto `httperr.Write` while keeping ADR-0012's `inventory` facade within budget via shared `providerhost/facade.{EnvLookup,WriteDisabled}` (`245/250` net lines), and proves zero prompt/secret/HITL leakage with 9 new unit test functions; post-final-edit targeted `go test -race` (`1,633` passed, `465` DB-gated skipped, `0` failed), `go vet`, and `govulncheck` (`0` affected) green.
- [Point 5 Cleanup: K8s `LLM_GATEWAY_URL` (`K8S-F1`), Finalizer 409 Retry & Cleanup Sweeper (`K8S-F4`), and Pipeline `"To completion"` Guard (2026-12-02)](point5-cleanup-k8s-composer-20261202.md) updates `values-standalone.yaml` (`LLM_GATEWAY_URL: "https://elitea-llm-gateway-grpc:8443"`) + `render-capabilities.sh`; adds bounded `409 Conflict` re-observe/retry on Kubernetes Pod `request_stop` and `cleanup` finalizer removal (`CONFLICT_ATTEMPTS = 5`) plus a bounded `DockerSupervisor` stopped-runtime cleanup retry sweeper backed by `PendingRuntimeCleanups` and `JobLedger::confirm_runtime_cleanup`/`pending_runtime_cleanup` (reusing `runtime_cleanup_confirmed_at`); and hides `"To completion"` while omitting `unattended` in `apps/elitea-web` whenever the resolved or `@`/`#`-addressed target is a pipeline (`pipeline` / `state_graph`).
- [Narrative Action Logs, Cross-Service Observability, and Static-Resume Polish (2026-12-02)](w1b-narrative-logs-observability-20261202.md) adds human-readable narrative action logs with zero secret/prompt leakage across Go Main, Rust Worker, Sandbox Supervisor, and Go LLM Gateway; binds W3C `traceparent` across HTTP, `command_outbox`, NATS/JetStream, `ModelService`, and Gateway; binds verified `execution_id` as `support_ref` across `model-rpc`/`model-client`/`llmproxy`/Gateway; configures `OTEL_EXPORTER_OTLP_ENDPOINT` for Gateway/DeepWiki/Inventory and clean no-op OTel exporters when unset; admits `pipeline_static_resume_v1` with explicit `native_agent.unsupported_profile` failure causes; and displays `Execution ID` in `FailureReference.tsx`.
- [Unpinned Chat Orchestrator (`Track E`, 2026-12-02)](unpinned-chat-orchestrator-20261202.md) ships Option A Orchestrator UX beside `LLMModelSelector` (`OrchestratorModeBadge` ON by default with raw-LLM toggle) and fixes `"Switch to model"` unselection persistence (`'__model__'` sentinel scoped per conversation across reloads & SPA navigation without falling back to `applications[0]`); adds proto `OrchestratorConfigV1`/`RootBudgetEnvelopeV1` + `InternalToolService` `{SearchCapabilities,DescribeCapability,AdmitDelegatedLaunch}`; wires Go Main `turntaking.PolicyOrchestrator`, `AudienceOrchestrator` (issued strictly for `Binding.Orchestrator == true` ad-hoc orchestrator executions backed by `execution_root_budgets`/`run_chain_links`), shared migration `0299_execution_root_budgets.sql` (`manifest_test` head `299`, including `used_child_spawns`), 64-item/16 KiB Stage 1 index + overflow search, transactional Stage 3 admission restricted strictly to internal mTLS `internaltoolgrpc` (public `/admit_launch` removed; `ReadWrite` tx locking `execution_root_budgets` `FOR UPDATE`, fail-closed missing budget row, atomic `used_child_spawns` reservation after all checks & `delegation_grants` load, `ActiveAncestorIDs` cycle/depth enforcement, fail-closed retired lookup), and HTTP `/search` + `/describe`; adds Rust `agents/orchestrator.rs` 3-stage progressive disclosure, normalized trust + XML-escaped `<capability_spec>` & `<conversation_instructions>` framing, fail-closed `grant_json` digest verification (`DELEGATION_GRANT_INVALID`), zero-dialog launch executing saved agents and YAML pipelines via `materialize_application_runtime` (pinned entity model, real Postgres sessions/checkpoints, `DelegationScope` narrowing), Class `F` fail-closed child HITL/static pause guard (`OrchestratorPauseGuardAgent` in `session.rs` halting the root LLM loop on `orchestrator.child_pause_unsupported` with zero follow-up turns), `spawn_agent` `inherit` default & read-only `ChildToolset` withholding `elitea_orchestrator`, and monotonic `RootBudgetTracker`; `cargo fmt --check`, Go `-race` (30 testable packages incl. `./internal/api` & `./internal/domain/turntaking`), `go vet`, `govulncheck` (`0`), Rust `elitea-platform-rpc` (`12/12`) + `elitea-worker-rust` (`125 passed, 0 failed, 1 pre-existing ignored` targeted) + `cargo clippy --all-targets -- -D warnings` + `cargo deny`, and Web static gates + `vitest` (`94/94` files, `894/894` tests) pass; live Docker/Playwright rehearsal and dynamic child HITL resume deferred.
- [Air-Gapped gVisor `run_skill_script` & Multi-Artifact Output/Linkage/Reuse (`PR 3-C` / `RFC PR 7+`, 2026-12-04)](skill-script-gvisor-artifacts-20261204.md) extends `SkillItemV1`, `InternalToolService.ReadSkillFile`, `SkillScriptSpecV1`, and `SandboxSupervisorService.FetchSkillScriptOutputs` (with regenerated Go and Python stubs); admits native air-gapped CPython (`revision == 6`, `/usr/local/bin/python3`, `env_empty: true`, `O_NOFOLLOW` + SHA-256 verification) in `elitea-code-runner`, split read-only Docker volumes (`/workspace/skill`, `/workspace/in`), K8s `RuntimeClass: gvisor` Pods (`skill-hydrator` single `/workspace/skill` `emptyDir` + `--no-same-owner --no-same-permissions --touch`, `output-harvester`, `elitea-code-deny-network`), writable bounded `/tmp` + `has_admission_policy()` guard + `180 MiB`/`3600s` global staging pruning, chunked `HydrateSandboxWorkspace` staging + streaming output harvest + `RunnerSkillScriptReceipt` -> canonical `SkillScriptExecutionReceipt` reconciliation preserving non-`"completed"` statuses, non-clobbering `ComposedToolCallConfirmation` gates, fail-closed non-`"trusted"` package checks, stored-XSS download hardening, flat conversation attachment keys persisted across `FullMessage`/`HITLPause`/`MixedPause`/`AuthorizationPause`, and OOXML/TAR/pixel-flood output inspection (`W3A-SKILL-01..06`); Go `-race`/`go vet`/`govulncheck` (`0`, at `138d79fe1`), `libs/rust` (`1961+4` passed, at `138d79fe1`), `elitea-code-runner` (`23+43+62+20` passed + `clippy`), Worker (`sandbox-supervisor` `142` passed, `9` ignored + default `9` passed + `clippy` + `cargo deny`), and Helm sandbox checks pass; `w3a-rehearse` live Docker/kind/browser proof deferred.
- [Orchestrator & Ephemeral Sub-Agent Runtime Parity (`Wave 4B`, 2026-12-07)](orchestrator-subagent-parity-20261207.md): exposes default-on `ask_user` (interactive only), `run_code` (when sandbox configured), and full skills package (`list_skills`, `load_skill`, `read_skill_file`, `run_skill_script`) on unpinned Orchestrator turns without `+ -> Modules` toggles while keeping `planner`/`image_generation`/`swarm`/`elitea_builder`/MCPs opt-in; propagates monotonic `SubAgentGrant::with_default_core_tools(interactive)` into ephemeral sub-agents (withholding `planner` via `WITHHELD_TOOLSETS` and documenting `max_steps` 30-step default in `tools.rs`/`orchestrator.rs`) with `ask_user_member_card` pause bubbling, `WorkerSubAgents::resume_paused` (`ChildToolset`, `BudgetedLlm`, `remaining_steps`, `-blocked` `WITHHELD_TOOLSETS` guard, `with_unanswered_tool_calls_kept(true)`), and bounded redacted `ChildIdentity.brief` persisted onto `subagent_v1` `started` / `subAgentLane.Brief`; normalizes `"null"` `GrantJson`/`FrozenApplicationJson`/`SpecJson` across `internaltoolgrpc` and `parse_and_verify_admitted_grants` (fixing `DELEGATION_GRANT_INVALID`) and preserves resolved entity `name` on refused/failed `launch_capability` payloads/traces; wires `/llm/v1/responses` (`model.proto`, `elitea-llm-wire::responses`, `elitea-model-rpc`, `modelgrpc`, Gateway `reasoning_summary.go`, `openai_compatible_facade`) plus Gemini `include_thoughts` and Claude adaptive `opus-4-6` `summarized` defaults without historical `Part::Thinking` bloat; filters hyphenated & snake_case `disable-model-invocation` in `listProjectSkillsSQL`; and preserves linear-time redacted error descriptions (including bare JWTs & JSON-keyed secrets) in `events.rs` & `agent_trace.go` (keeping signed `Code` traces `tool_output == nil`); `libs/rust` (`1969+56+5` passed, `1` ignored + fmt/clippy/`cargo deny`), Worker (`agents::` + transport/protocol + fmt/clippy/`cargo deny`), Go Main (`repos`/`agentexecution`/`internaltoolgrpc`/`modelgrpc` `-race` + `go vet` + `govulncheck` `0`), Gateway (`llmproxy` `-race` + `go vet`), and legacy-name/secret scans pass; live Postgres/browser rehearsal deferred.
