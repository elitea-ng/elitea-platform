# Point 5 ETL Acceptance on Compose (`p5main`) and Kubernetes (`p5k8s`)

| Item | Value |
| --- | --- |
| Date | 2026-12-01 (documented 2026-12-02) |
| Branch | `docs/point5-etl-acceptance-20261201` (based on `origin/main` `0647686b5`; deployed evidence captured against `origin/main` `1becef1b0`) |
| Scope | Point 5 §6 documentation and evidence closure covering Compose ETL acceptance (`p5main`: §4.1 preflight/smoke, §4.4 concurrent cross-project isolation, §4.2 6/6 crash matrix) and Kubernetes ETL acceptance (`p5k8s`: §4.3 `K8S-NETPOL`, `K8S-HAPPY`, `K8S-WORKER-KILL`, `K8S-NODE-DRAIN`), plus honest follow-up ledger (`K8S-F1`..`K8S-F4`, Compose `ETL-HTTP-UNKNOWN-CLASS-C` `compose_answer`, and composer `"To completion"` toggle). |
| Components | Docs only (`services/elitea-worker-rust/docs/source-mapping/point5-etl-acceptance-20261201.md`, `services/elitea-worker-rust/docs/source-mapping/README.md`, `services/elitea-worker-rust/docs/recovery-guarantees.md`). Zero code or migration changes in this PR. |

## Business behaviour and scope

- **Business behaviour taken from the current platform reference (`handoffs/point5-wave1-20261008/ACCEPTANCE-ETL.md`, `scripts/acceptance/etl/README.md`):**
  - A Databricks-style medallion ETL DAG (`etl_job.yaml` calling `bronze_ingest.yaml`, `silver_clean.yaml` -> `silver_batch.yaml`, `gold_build.yaml` -> `load_postgres.yaml` || `load_mysql.yaml`, `quality_gate` Router + `approve_publish` HITL, `publish` Parallel `write_report` || `send_webhook`, and `compose_answer` LLM + `print_answer` Printer).
  - Exercises every Point 5 node family: `Code` (Python with `python-dateutil`/`pycountry` prepared packages, Python, JavaScript, TypeScript), `Split Out` (`row_field`, `rows_field`, `list`), `Aggregate` (`plain` and `split_out` + `regroup: parent`), `Map` (`max_concurrency: 8`), `Parallel` (child pipelines and direct `toolkit` / `http` branches), `HTTP` (`GET` FX rates with retry; `POST` completion webhook with `idempotency_key`), `DB` (real PostgreSQL 18 and TLS-verified MySQL 8.4 read/write transactions with `elitea_effects` marker reconciliation), `Router`, `HITL`, `State Modifier` + typed reducers, `Toolkit` (artifact), `Application` (saved child pipelines), `LLM`, `Printer`, and `5b` node `settings:`.
  - Exact manifest oracles on `orders-1k` (`1,000` rows, `3` batches: `988` valid rows, `12` rejected = `12,000 ppm`, `qty = 5,451`, `net_amount_usd = 1253957.30`, `order_ids_sha256 = b1042e3dcac4b734524371b47833cb37d2004334e9685a489cf167cea280ca7b`) and `orders-gate-1k` (`1,000` rows, `3` batches: `970` valid rows, `30` rejected = `30,000 ppm`, `qty = 5,316`, `net_amount_usd = 1223732.76`, `order_ids_sha256 = ff15c8e6a03f3d7ec9124c04024e3e7cb4a0ee5ef6f28009e62bf7466c514c0a`).
- **What was deliberately not ported:**
  - Ephemeral/unbounded Arbiter task state and "lost, run again from scratch" crash behavior from the previous Python runtime and SDK platform; replaced by claim-fenced `agentstate` checkpoints, `execution_http_effects` (`Lookup` before `Begin`), transactional warehouse markers (`elitea_effects`), and durable HITL pause/continuation identities (`continue-static/...`).
- **Dataset & scope honesty:**
  - `p5main` and `p5k8s` deployed runs executed `orders-1k` (`3` batches) and `orders-gate-1k` (`3` batches, HITL pause). The full `24,000`-row (`60` batches), `orders-limit` (`25,600` rows / `64` batches), and `orders-limit-plus-1` (`25,601` rows / `65` batches) variants were validated separately via `etlctl.py sqlcheck` (`24,000` rows on PG 18 & MySQL 8.4) and `recursion_limit_tests.rs` (`pipeline-recursion-limit-20261201.md`), not on live `p5main`/`p5k8s` stacks.

## Changed paths

- `services/elitea-worker-rust/docs/source-mapping/point5-etl-acceptance-20261201.md`
- `services/elitea-worker-rust/docs/source-mapping/README.md`
- `services/elitea-worker-rust/docs/recovery-guarantees.md`

## Deployed Stacks & Image Integrity (`origin/main` `1becef1b0`)

### Compose stack (`p5main`)

- **Base URL:** `http://p5main.localhost:18700/app/`
- **Images (`p5-main` cohort at `1becef1b0`):**
  - `ghcr.io/elitea-ng/elitea-main:p5-main` — `sha256:0c499ef2b9dfdf459a3169d05e9ae1672a85b57251e41a83ebd72c068efa9881`
  - `ghcr.io/elitea-ng/elitea-web:p5-main` — `sha256:feb293548993e98db74318fb39a98ed9d1fe962bf404cb62652c150804cd0c46`
  - `ghcr.io/elitea-ng/elitea-worker-rust:p5-main` — `sha256:d1436f6eacf0e90da50629a9cca1601f328b07fe2acb54a12c2e6447ef085e58`
  - `ghcr.io/elitea-ng/elitea-sandbox-supervisor:p5-main` — `sha256:fdf57f11a91cc4a79267e524d084b9b4be377960eb2116134b2693ddd89b24e9`
- **Binary checks (`#1160`):**
  - `elitea-worker-rust:p5-main`: marker `pipeline_recursion_limit_v1` `count=1` (binary-check OK)
  - `elitea-sandbox-supervisor:p5-main`: marker `elitea-sandbox-supervisor` `count=1` (binary-check OK)

### Kubernetes cluster (`p5k8s`)

- **Cluster:** `kind` cluster `p5k8s` (`p5k8s-control-plane` `tier=infra`, `p5k8s-worker` & `p5k8s-worker2` labeled `elitea.ai/sandbox=true`), Calico `v3.30.3`, `cert-manager` `v1.19.2`, sandbox `RuntimeClass` `gvisor` (`runsc`).
- **Registry digests (`p5k8s-registry:5000/...` at `1becef1b0`):**
  - `elitea-main`: `sha256:0c499ef2b9dfdf459a3169d05e9ae1672a85b57251e41a83ebd72c068efa9881`
  - `elitea-web`: `sha256:feb293548993e98db74318fb39a98ed9d1fe962bf404cb62652c150804cd0c46`
  - `elitea-worker-rust`: `sha256:d1436f6eacf0e90da50629a9cca1601f328b07fe2acb54a12c2e6447ef085e58`
  - `elitea-sandbox-supervisor`: `sha256:fdf57f11a91cc4a79267e524d084b9b4be377960eb2116134b2693ddd89b24e9`
  - `elitea-llm-gateway`: `sha256:2eabebc12cdde9faf841c2fc9f38e9ba19a3e15ede93b30e76e061e60240c80e`
  - `elitea-code-runner-deno`: `sha256:c9d8b5b08f97129b040f33cdc5f4cba7f9014920a4eb8abb6a4e561157965a7f`
  - Supporting images: `staging-init` (`sha256:950206c37262dd86c55659797f6ee418fee30535072f65a82ed470d985f5cda5`), `pgvector` (`sha256:9bfe4cf3b6d4ee50bf19d3f4f76885f473eb1223e22d367ff110e99f5f90fc13`), `rustfs` (`sha256:42edb61d588775f9431ff436216d14392d2234d4eb2ed68321569fbf7245b36b`), `rustfs-rc` (`sha256:67beaa523de00042cd8b2a29f1e341e066a8406769982ac8022e7864d8fe6458`), `nats` (`sha256:859308b29e6774fd0e1800aa668eb1d99f1002e380a20afa99f25c50579ab1ce`), `nats-box` (`sha256:46df36b307645b57c1d2177eaa985f5461ea3915bf00c938103f4ee63712e290`), `warehouse-mysql` (`sha256:88b9c60a44c8864787b96e8254cd050c4af5e82fea6edf08225546f447b43a31`).

## Compose ETL Acceptance (`p5main`, `p5main-compose-evidence.json`)

### §4.1 Preflight & smoke

- `verify_profile`: `50 passed, 0 failed`.
- Baseline `orders-1k` and `orders-gate-1k` pipelines executed end-to-end against TLS-only `warehouse-pg`, TLS-only `warehouse-mysql`, TLS `etl-mocks`, RustFS, NATS JetStream, and `elitea-llm-gateway` (`dev.elitea.ai`).

### §4.4 Concurrent cross-project isolation

Two concurrent `orders-1k` runs were launched in separate projects by distinct actors and verified across runtime, warehouse, artifact, mock, and authorization boundaries:

| Run | Project | Actor | `run_id` | `execution_id` | Settlement / Claims | Warehouse Oracle (PG & MySQL) | Artifacts / Mock |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `conc-p1` | `2` | `3` | `conc-p1-0e914db580d015e2` | `8004e45c2781e79916e62acc2b7126a5` | `SUCCEEDED`, `claim_attempt=1`, `lease_epoch=1`, `settlement_receipt_id=81915831306e416d29320d681a449afa`, `4` `http_effects` (`fx` x3 `200`, `webhook` `201 seq=7`) | `rows=988`, `distinct_order_ids=988`, `qty=5451`, `net=1253957.30`, `gold_daily=92`, `gold_country=12`, `gold_channel=4`, `etl_runs_status=merged` | `rejects_exact_sha_match=true` (`14` lines, `12000 ppm`), `mock.ok=true`, browser screenshot `final_step_67.png` |
| `conc-p2` | `120` | `10` | `conc-p2-0e914db580d015e2` | `7a64ca8f5f4610d6ba4ccf8d39430967` | `SUCCEEDED`, `claim_attempt=1`, `lease_epoch=1`, `settlement_receipt_id=81c4e3063ba652574827e48958086ae7`, `4` `http_effects` (`fx` x3 `200`, `webhook` `201 seq=8`) | `rows=988`, `distinct_order_ids=988`, `qty=5451`, `net=1253957.30`, `gold_daily=92`, `gold_country=12`, `gold_channel=4`, `etl_runs_status=merged` | `rejects_exact_sha_match=true` (`14` lines, `12000 ppm`), `mock.ok=true` |

- **Cross-project / cross-actor isolation checks:**
  - `user2` (Project `120`) reading Project `2` artifact: HTTP `403`.
  - `user2` reading Project `2` conversation `888` (plural route): HTTP `404`; singular route: HTTP `403`.
  - Artifact buckets remained disjoint (`p2_keys` contains only Project `2` inputs plus `conc-p1-*` outputs; `p120_keys` contains only Project `120` inputs plus `conc-p2-*` outputs).

### §4.2 Compose crash matrix (6/6 passing)

| Scenario | `run_id` / Dataset | `execution_id` (`conv_id`) | Fault Injected | Claims / Recovery Mode | PG & MySQL Oracle + Artifacts + Mock |
| --- | --- | --- | --- | --- | --- |
| `ETL-SUPERVISOR-MAP` | `crash-sup-1-0e914db580d015e2` (`orders-1k`) | `883aca39864f9fc171620781d98cb208` (`889`) | Killed `elitea-p5main-elitea-sandbox-1` at `77.81 s` (`scopes=5, http_effects=1`), restarted `81.78 s` | `claims=1`, `lease_epoch=1`, `SETTLED`/`NONE`, receipt `8fa7faa01b2b454a8fbbbf7705215127`; `4` `http_effects` (`seq=12`) | `SUCCEEDED` (`301.99 s`), 0 leftover runners; PG & MySQL `988/988/5451/1253957.30`, `rejects_exact_sha_match=true`, `mock.ok=true`, 1 finalized message (`7518`) |
| `ETL-MAIN-MIDRUN` | `crash-main-1-0e914db580d015e2` (`orders-1k`) | `eabd9f5e11bfafbb9b51036d5472f499` (`890`) | Killed `elitea-p5main-elitea-main-1` at `89.79 s` (`scopes=5, http_effects=1`), restarted `99.24 s` | `claims=2`, `lease_epoch=2` (claim 1 `LEASE_EXPIRED`, claim 2 `SETTLED` / `AGENT_MODEL_CHECKPOINT`), receipt `321fb1bebd7e2a0217cdcdfcf967116b`; `4` `http_effects` (`seq=16`) | `SUCCEEDED` (`285.38 s`), 0 leftover runners; PG & MySQL `988/988/5451/1253957.30`, `rejects_exact_sha_match=true`, `mock.ok=true`, 1 finalized message (`7520`) |
| `ETL-NATS-MIDRUN` | `crash-nats-1-0e914db580d015e2` (`orders-1k`) | `bd3bf86d63611ca96c247d837f7b2d1e` (`891`) | Killed `elitea-p5main-nats-1` at `55.07 s` (`scopes=5, http_effects=1`), restarted `58.34 s` | `claims=1`, `lease_epoch=1`, `SETTLED`/`NONE`, receipt `b2d9d652f065ef8738bb90c9d4e640eb`; `4` `http_effects` (`seq=20`) | `SUCCEEDED` (`168.68 s`), 0 leftover runners; PG & MySQL `988/988/5451/1253957.30`, `rejects_exact_sha_match=true`, `mock.ok=true`, 1 finalized message (`7522`) |
| `ETL-WORKER-DB-LOAD` | `crash-db-1-0e914db580d015e2` (`orders-1k`) | `ffd6771395ed61ecb94d23360ea1a1d1` (`892`) | Killed `elitea-p5main-elitea-worker-1` at `132.77 s` (`scopes=8, staging_batches=3`), restarted `136.09 s` | `claims=2`, `lease_epoch=2` (claim 1 `LEASE_EXPIRED`, claim 2 `SETTLED` / `AGENT_MODEL_CHECKPOINT`), receipt `fc2201e4b27359888423736ca9b408b6`; `4` `http_effects` (`seq=24`) | `SUCCEEDED` (`222.2 s`), 0 leftover runners; PG & MySQL `988/988/5451/1253957.30`, `rejects_exact_sha_match=true`, `mock.ok=true`, 1 finalized message (`7524`) |
| `ETL-HTTP-UNKNOWN-CLASS-C` | `crash-http-1-0e914db580d015e2` (`orders-1k`) | `7c2ccdfd2dbd1dd1daa2d7b724d3d936` (`893`) | `etl_mock` fault `accept_then_drop` on `POST etl_webhook.complete` (`seq=28`, `outcome=accepted_dropped`, `status=0`) | `claims=1`, `lease_epoch=1`, `SETTLED`/`NONE`, receipt `c822830199ee3e244ee3d9c2c4736ac1`; `fx` x3 `completed`, webhook effect `0c917b0bb521a1915920b60b625fbfade624450d78117fcf5eb67d690cecc7e7` `state=uncertain`, `failure_code=reconciliation_required`, `attempt=0` | `SUCCEEDED`, 0 leftover runners; mock `webhook_for_run: accepted=1, duplicate=0, conflict=0, requests=1, violations=[]`; PG & MySQL `988/988/5451/1253957.30`, `rejects_exact_sha_match=true`. See follow-up #5 on `compose_answer` text (`id=7526`). |
| `ETL-HITL-PARKED-RESTART` | `crash-hitl-1-20fef69d9899a6a4` (`orders-gate-1k`) | Pre-HITL `6ca982520197acc9be17198d5e519c3a`, continuation `313a8a90a7f39f352f67f761d541b8c6` (`894`) | Stack restarted while HITL `approve_publish` was parked, browser reloaded, then `Approved` | Both jobs `claims=1`, `lease_epoch=1`, `SETTLED`/`NONE` (receipts `0e2b7214c261bdc3c0983e9357162163` and `f89d491523a47ee50ef13850f0b91be6`); webhook `201 seq=32` in continuation | `SUCCEEDED`, 0 leftover runners; PG & MySQL `970/970/5316/1223732.76`, `rejects_exact_sha_match=true` (`32` lines, `30000 ppm`), `mock.ok=true`, browser screenshots `final_step_94.png`, `final_step_100.png`, `final_step_108.png` |

## Kubernetes ETL Acceptance (`p5k8s`, `p5k8s-evidence.json`)

### §4.3 `K8S-NETPOL`

Three-namespace probe matrix (`all_passed: true`, `mismatches: []`, `leftover_pods: []` in both sandbox namespaces):

- **`elitea-code-execution`:** All `10` probes (`dns_pypi`, `tcp_pypi_443`, `tcp_pypi_80`, `tcp_1111_443`, `tcp_wh_pg`, `tcp_etl_mocks`, `tcp_postgres_ip`, `tcp_postgres_dns`, `tcp_main_ip`, `tcp_main_dns`) blocked (`ok: false`, `gaierror` DNS failure or `TimeoutError`).
- **`elitea-python-preparation`:** `dns_pypi` (`ok: true`) and `tcp_pypi_443` (`ok: true`) permitted; all `8` remaining probes (`tcp_pypi_80`, `tcp_1111_443`, `tcp_wh_pg`, `tcp_etl_mocks`, `tcp_postgres_ip/dns`, `tcp_main_ip/dns`) blocked (`ok: false`).
- **`default`:** `dns_pypi`, `tcp_pypi_443`, `tcp_pypi_80`, `tcp_1111_443`, `tcp_wh_pg`, `tcp_etl_mocks`, `tcp_postgres_ip/dns` (`8/8`) permitted; `tcp_main_ip` and `tcp_main_dns` blocked by ingress policy (`ok: false`).

### §4.3 Execution & fault matrix (`orders-1k`, 3/3 passing)

| Scenario | `run_id` | `execution_id` (`conv_id`) | Fault & Recovery | Sandbox / gVisor / Cleanup | 4-Layer Oracle |
| --- | --- | --- | --- | --- | --- |
| `K8S-HAPPY` | `k8s-happy-4-0e914db580d015e2` | `90f4c80e191787ec37135e057a04bb64` (`890`) | `none`; `claims=1`, `lease_epoch=1`, `SETTLED`/`NONE`, receipt `85915e81cbd3baba9515ce6b8b1c2c6b`, `4` `http_effects` (`seq=12`) | `27` `agentstate` sandbox jobs (all `completed`), `14` `code_pod_runtime_class_verified` (`gvisor` / `runsc`) logs, `sandbox_cleanup` empty in both namespaces & `agentstate` | PG & MySQL `988/988/5451/1253957.30` (`order_ids_sha256=b1042e3dcac4b734524371b47833cb37d2004334e9685a489cf167cea280ca7b`, `gold_daily=92`, `gold_country=12`, `gold_channel=4`, `etl_runs_status=merged`); `rejects_exact_sha_match=true` (`14` lines, `12000 ppm`); `mock.ok=true`; chat `finalized_agent_groups=1`, `answer_len=430` |
| `K8S-WORKER-KILL` | `k8s-wkill-1-0e914db580d015e2` | `ba7db2f1e30eb749ba94a51de72e9536` (`891`) | Killed `elitea-worker-76f97d5c94-5hhtw` (`p5k8s-worker`) at `180.99 s` (`scopes=8, staging_batches=3`); replacement `elitea-worker-76f97d5c94-qb69s` (`p5k8s-worker`) ready at `183.14 s`; `claims=2`, `lease_epoch=2` (`LEASE_EXPIRED` -> `AGENT_MODEL_CHECKPOINT`), receipt `cc8000312f5b98cd2e32119eb889dacd`, `4` `http_effects` (`seq=16`) | All observed sandbox pods `runtimeClassName: gvisor`; `sandbox_cleanup` empty in both namespaces & `agentstate` | `SUCCEEDED` (`273.79 s`); PG & MySQL `988/988/5451/1253957.30`, `rejects_exact_sha_match=true`, `mock.ok=true`, chat `finalized_agent_groups=1`, `answer_len=299` |
| `K8S-NODE-DRAIN` | `k8s-drain-1-0e914db580d015e2` | `bed8e0b994f66ee5109919831b38a27c` (`892`) | Drained `p5k8s-worker` at `80.13 s` (`scopes=5, http_effects=1`); evicted `elitea-worker-76f97d5c94-qb69s`, replacement `elitea-worker-76f97d5c94-cxsrz` scheduled on `p5k8s-worker2` at `112.29 s`; `claims=2`, `lease_epoch=2` (`LEASE_EXPIRED` -> `AGENT_MODEL_CHECKPOINT`), receipt `6bd89e0c8083be14559d253013b03864`, `4` `http_effects` (`seq=20`) | `58` sandbox jobs in drain (`27` prep, `31` exec, all `completed`); `running_pods_total=0`, `agentstate_active_sandbox_jobs=[]`; **1 leftover `0/1 Completed` prep pod** (`K8S-F4`) | `SUCCEEDED`; PG & MySQL `988/988/5451/1253957.30`, `rejects_exact_sha_match=true`, `mock.ok=true`, chat `finalized_agent_groups=1`, `answer_len=461` |

## Tests with counts and skips

- **PR branch (`docs/point5-etl-acceptance-20261201`):** Documentation-only change (`0` Rust/Go/Web source edits; `0` unit/integration test suites re-run on this docs branch).
- **Deployed Compose acceptance (`p5main`, commit `1becef1b0`):**
  - `verify_profile`: `50 passed, 0 failed`.
  - `§4.4` concurrent isolation: `2/2` passed (`conc-p1`, `conc-p2`), `3/3` cross-project negative authz checks passed (`403`, `404`, `403`).
  - `§4.2` crash matrix: `6/6` passed (`ETL-SUPERVISOR-MAP`, `ETL-MAIN-MIDRUN`, `ETL-NATS-MIDRUN`, `ETL-WORKER-DB-LOAD`, `ETL-HTTP-UNKNOWN-CLASS-C`, `ETL-HITL-PARKED-RESTART`).
- **Deployed Kubernetes acceptance (`p5k8s`, commit `1becef1b0`):**
  - `K8S-NETPOL`: `3/3` namespace probe profiles passed (`all_passed=true`, `0` mismatches, `0` leftover pods).
  - `§4.3` ETL scenarios: `3/3` passed (`K8S-HAPPY`, `K8S-WORKER-KILL`, `K8S-NODE-DRAIN`), with `K8S-F4` recorded on `K8S-NODE-DRAIN` cleanup.
- **Skips / deferred live coverage:** `orders.csv` (`24,000` rows), `orders-limit.csv` (`25,600` rows), and `orders-limit-plus-1.csv` (`25,601` rows) were not executed on live `p5main`/`p5k8s` stacks; click-by-click Flow Editor authoring was replaced by API seeding (see Fixture Creation Honesty).

## Performance, Durability, Resilience & Security

| Property | Mechanism (`path:line`) | Proving Test / Evidence | Measured Result |
| --- | --- | --- | --- |
| Performance | `PIPELINE_RECURSION_LIMIT = 100` across root, saved-child, and Parallel subgraphs (`services/elitea-worker-rust/src/agents/graph/compiler.rs:109`, `agent.rs:504`, `application.rs:802`, `parallel.rs:1074`); bounded Map concurrency (`max_concurrency: 8` in `scripts/acceptance/etl/pipelines/silver_clean.yaml`). | `p5main` `§4.2`/`§4.4` (`5` crash/concurrent `orders-1k` runs), `p5k8s` `§4.3` (`3` `orders-1k` runs), `recursion_limit_tests.rs:298-580` (`origin/main`). | Elapsed wall times: `168.68 s` (`ETL-NATS-MIDRUN`), `222.2 s` (`ETL-WORKER-DB-LOAD`), `285.38 s` (`ETL-MAIN-MIDRUN`), `301.99 s` (`ETL-SUPERVISOR-MAP`), `273.79 s` (`K8S-WORKER-KILL`); zero pool timeouts or recursion-limit rejections. |
| Durability | Claim lease & `AGENT_MODEL_CHECKPOINT` recovery (`services/elitea-main/internal/infra/db/repos/claims.go:529`); `execution_http_effects` `Lookup`-before-`Begin` ledger (`http_action_effects.go`); `elitea_effects` transactional warehouse markers (`load_postgres.yaml`, `load_mysql.yaml`); deterministic HITL continuation keys (`continue_static.go:220`). | `ETL-MAIN-MIDRUN`, `ETL-WORKER-DB-LOAD`, `ETL-HTTP-UNKNOWN-CLASS-C`, `ETL-HITL-PARKED-RESTART`, `K8S-WORKER-KILL`, `K8S-NODE-DRAIN`. | `claims=2, lease_epoch=2` takeovers on Main/Worker kills/drains settled once (`rows=988` PG & MySQL, `0` duplicate `order_id`s); Class C webhook recorded `uncertain/reconciliation_required` with `attempt=0` and `mock requests=1, duplicate=0`; HITL restart settled once (`970` rows). |
| Resilience | Supervisor restart / `emptyDir`-independent sandbox recovery, NATS JetStream reconnect, and node-drain Pod rescheduling (`p5k8s-worker` -> `p5k8s-worker2`); Class C unknown external effect isolation (`on_error: continue`). | `ETL-SUPERVISOR-MAP`, `ETL-NATS-MIDRUN`, `ETL-HTTP-UNKNOWN-CLASS-C`, `K8S-NODE-DRAIN`. | All `6/6` Compose and `3/3` Kubernetes scenarios settled `SUCCEEDED` with exact PG/MySQL/artifact/mock parity; `K8S-NODE-DRAIN` completed `58/58` sandbox jobs across drain (`K8S-F4` left 1 `0/1 Completed` prep Pod). |
| Security | Project/actor authorization on artifacts and conversations (`§4.4`); `gvisor (runsc)` RuntimeClass enforcement in Kubernetes sandbox namespaces; Calico `K8S-NETPOL` default-deny egress (`elitea-code-execution`) and TCP-443 PyPI-only egress (`elitea-python-preparation`). | `p5main` `§4.4` negative authz checks; `p5k8s` `K8S-NETPOL` (`3` namespaces, `10` probes each) and `14` `code_pod_runtime_class_verified` supervisor events. | Cross-project artifact read `403`, conversation reads `404`/`403`; `10/10` probes blocked in `elitea-code-execution`; `8/8` non-PyPI probes blocked in `elitea-python-preparation`; all sandbox pods verified `gvisor`/`runsc`. |

## Recovery Guarantees (§2)

| Component × Phase | Class | Enforcing Code (`path:line`) | Proving Evidence (`p5main` / `p5k8s`) |
| --- | --- | --- | --- |
| Main × P02–P13 (mid-run kill during `Map`/`Parallel` ETL) | **R — Resume** | `services/elitea-main/internal/infra/db/repos/claims.go:529`, `outbox_publisher.go`, `execution_child_scopes.go` | `ETL-MAIN-MIDRUN` (`eabd9f5e11bfafbb9b51036d5472f499`, `claims=2`, `lease_epoch=2`, `AGENT_MODEL_CHECKPOINT`, `988` PG/MySQL rows, `1` webhook delivery `seq=16`) |
| Worker × P05 / P13 (mid-DB load kill on Compose & Kubernetes, plus node drain) | **R — Resume** / **I — Idempotent retry** | `claims.go:529`, `db_action_runtime.rs`, `parallel.rs:1074`, `application.rs:802` | `ETL-WORKER-DB-LOAD` (`ffd6771395ed61ecb94d23360ea1a1d1`), `K8S-WORKER-KILL` (`ba7db2f1e30eb749ba94a51de72e9536`), `K8S-NODE-DRAIN` (`bed8e0b994f66ee5109919831b38a27c`) — all `claims=2, lease_epoch=2`, `988` rows, `0` duplicates |
| Worker / Main × P05 (`POST etl_webhook.complete` `accept_then_drop`) | **C — Reconcile** | `services/elitea-main/internal/infra/db/repos/http_action_effects.go`, `services/elitea-worker-rust/src/agents/graph/http_action_runtime.rs` | `ETL-HTTP-UNKNOWN-CLASS-C` (`7c2ccdfd2dbd1dd1daa2d7b724d3d936`): `execution_http_effects` `state=uncertain`, `failure_code=reconciliation_required`, `attempt=0`; `etl_mock` `requests=1, duplicate=0` |
| Supervisor × P09–P10 / P13 (mid-Map kill on Compose) | **R — Resume** | `services/elitea-worker-rust/src/sandbox/docker_supervisor.rs`, `ledger.rs` | `ETL-SUPERVISOR-MAP` (`883aca39864f9fc171620781d98cb208`): `elitea-p5main-elitea-sandbox-1` killed at `77.81 s`, restarted `81.78 s`, `claims=1`, `0` leftover runners, `SUCCEEDED` |
| Supervisor × P09 / P15 (Kubernetes prep Pod finalizer cleanup during node drain) | **R — Resume** (job result) / **G** (`K8S-F4`, `G-SUP-09` Pod cleanup) | `services/elitea-worker-rust/src/sandbox/kubernetes/client.rs:346-365`, `docker_supervisor.rs:768-780` | `K8S-NODE-DRAIN` (`bed8e0b994f66ee5109919831b38a27c`): `58/58` jobs completed, `0` running pods, `1` leftover `0/1 Completed` prep Pod retained `sandbox.elitea.ai/receipt` finalizer |
| NATS × P02–P13 (mid-run broker restart on Compose) | **R — Resume** | `services/elitea-main/internal/runtimecomposition/nats.go`, `services/elitea-worker-rust/src/execution/agent_lease.rs` | `ETL-NATS-MIDRUN` (`bd3bf86d63611ca96c247d837f7b2d1e`): `elitea-p5main-nats-1` killed `55.07 s`, restarted `58.34 s`, `claims=1`, `SUCCEEDED` |
| Main / Worker / Web × P06 (HITL `approve_publish` parked across full stack restart + reload) | **R — Resume** | `services/elitea-main/internal/application/agentexecution/continue_static.go:220`, `apps/elitea-web` SSE replay | `ETL-HITL-PARKED-RESTART` (`6ca982520197acc9be17198d5e519c3a` -> `313a8a90a7f39f352f67f761d541b8c6`, `conv=894`): `SUCCEEDED`, `970` PG/MySQL rows, reload screenshots `final_step_94.png`, `final_step_100.png`, `final_step_108.png` |

## Real-browser evidence & fixture creation honesty

- **Browser evidence:**
  - `p5main` (`http://p5main.localhost:18700/app/`): Playwright browser evidence captured for `conc-p1` (`final_step_67.png`) and `ETL-HITL-PARKED-RESTART` across pre-crash HITL (`final_step_94.png`), post-restart browser reload with pending HITL (`final_step_100.png`), and post-approval reload final state (`final_step_108.png`).
  - `p5k8s`: Chat finalization (`finalized_agent_groups=1`, single final assistant message matching `task_id`) was verified via DB/API oracles (`conv=890, 891, 892`) rather than interactive Playwright UI clicks.
- **Fixture creation honesty:**
  - On `p5main`, fixtures (pipelines, artifacts, HTTP/DB rules, credentials) were seeded via the authenticated platform HTTP API (`seed_p5main.py`).
  - On `p5k8s`, the database baseline restored `product-real-models-main-ce2756fad.dump` into `elitea` Postgres, and Project `2` was seeded via the authenticated platform HTTP API (HS512 PAT for `user_id=3`) using the `7` verbatim YAML files from `scripts/acceptance/etl/pipelines/` at `origin/main` `1becef1b0`. Manual click-by-click Flow Editor authoring was not performed during these runs.

## Follow-ups

1. **`K8S-F4` (`G-SUP-09`) — Leftover `0/1 Completed` Kubernetes preparation Pod after node drain:** `K8S-NODE-DRAIN` left Pod `elitea-code-72958fbee801c3afbeb09025dd92817eb250a3b0cb261ca6` (`uid: 2714a19b-6207-4c7e-81be-922bf5476d09`, `phase: Succeeded`, `deletionTimestamp: 2026-12-01T20:05:25Z`) retaining finalizer `sandbox.elitea.ai/receipt` after supervisor logged `WARN stopped runtime cleanup needs retry` (`20:05:25.069Z`). Caused by `services/elitea-worker-rust/src/sandbox/kubernetes/client.rs:346-365` using an optimistic `resourceVersion` merge patch without `409` retry and `services/elitea-worker-rust/src/sandbox/docker_supervisor.rs:768-780` having no retry sweeper for `cleanup_pending`; risks exhausting `sandboxKubernetes.preparation.maxPods: 4` `ResourceQuota` (`deploy/helm/elitea/values.yaml:8378`).
2. **`K8S-F1` — `values-standalone.yaml` default `LLM_GATEWAY_URL` mismatch:** `deploy/helm/elitea/values-standalone.yaml:302` sets `LLM_GATEWAY_URL: "https://elitea-llm-gateway:8443"`, whereas the headless gRPC Service and TLS SAN are `elitea-llm-gateway-grpc:8443` (observed on `k8s-happy-1`/`k8s-happy-2` before overriding to `https://elitea-llm-gateway-grpc:8443`).
3. **`K8S-F2` — `sandboxKubernetes.preparation.resolverCidrs` multi-CDN rotation:** Recorded in `p5k8s-evidence.json`: single `/32` CDN pins in `deploy/helm/elitea/values.yaml:8386` broke on `cdn.jsdelivr.net` multi-CDN DNS rotation (Fastly `151.101.x.x` <-> Cloudflare `104.16.x.x`), causing `180 s` `sandbox.deadline_exceeded` on `k8s-happy-2`. Resolved in deployment values with TCP `443` CIDR blocks `151.101.0.0/16`, `104.16.0.0/13`, `172.64.0.0/13`; keep operator Helm guidance updated.
4. **`K8S-F3` — Restored DB `egress_allowlist` rows arm strict gateway filtering:** Recorded in `p5k8s-evidence.json`: `product-real-models-main-ce2756fad.dump` contains `2` fixture `egress_allowlist` rows, arming strict gateway filtering and rejecting `dev.elitea.ai` until `GATEWAY_EGRESS_ALLOWLIST=dev.elitea.ai:443` (`deploy/helm/elitea/values.yaml:5576`) was set (observed on `k8s-happy-3`).
5. **Compose `ETL-HTTP-UNKNOWN-CLASS-C` `compose_answer` chat text:** While the backend Class C contract passed (`execution_http_effects` `state=uncertain`, `failure_code=reconciliation_required`, `attempt=0`, `etl_mock` `accepted_dropped`, `requests=1, duplicate=0`, worker logged `pipeline.node.failed_continued` with `pipeline.http.failed`), `compose_answer` chat message `7526` (`conv=893`) stated `"Published outputs succeeded for write_report ... and send_webhook"` without surfacing the `send_webhook` error from `node_errors`.
6. **Composer `"To completion"` toggle shown & defaulted ON for pipeline targets:** `apps/elitea-web/src/widgets/chat-box/ui/ChatBox.tsx:109` passes `offered = !editorTest` to `useChatBoxUnattended` (`apps/elitea-web/src/widgets/chat-box/model/useChatBoxUnattended.ts:42`, `runChoice.ts:26-28`) without excluding pipeline targets (`entity_name === 'pipeline' || entity_settings?.agent_type === 'pipeline'`), defaulting `"To completion"` ON, resetting `[pressed]` on reload, and sending `unattended: grant` to Main (`start.go:539-554`) even for pipeline runs.
7. **Full `24,000`-row / `64`-batch live cluster run:** Re-run `orders.csv` (`60` batches), `orders-limit.csv` (`64` batches), and `orders-limit-plus-1.csv` (`65` batches -> `etl.too_many_batches`) on live Compose/Kubernetes stacks once items 1–6 are addressed.
