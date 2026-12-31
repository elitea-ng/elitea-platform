# `deploy/` — how EliteA is deployed

Two delivery paths, deliberately not one:

- **compose** (`docker-compose*.yml`) — local development, E2E and the
  standalone full stack. Runs the whole topology on one host.
- **Helm + ArgoCD** (`helm/`, `argocd/`) — Kubernetes. Composition is
  **app-of-apps**, not an umbrella chart.

> This machine uses **podman**: `podman compose up -d`, not `docker compose`.

Agent execution (the chat send path) is gated on `ELITEA_RUNTIME_ENABLED`, which
is a provisioning exercise rather than a flag — the NATS JetStream command bus
(and its two NATS client identities), three mTLS listeners,
a SAN-bearing workload certificate, an Ed25519 signing keyring, production auth
and a workload-session row. [`runtime/README.md`](runtime/README.md) documents
that contract and the permission rules its material must satisfy.

## Compose — the standalone stack

`deploy/docker-compose.standalone-full.yml`, driven by
`deploy/scripts/standalone-stack.sh`, is the one-host path: the whole topology,
including the runtime plane, on one machine.

The agent worker is the native Rust worker by default (the Rust overlay,
`docker-compose.standalone-rust-agent.yml`, is applied for you, and elitea-main
is told `ELITEA_WORKER_IMPLEMENTATION=rust` and `ELITEA_INDEXING_RUNTIME=rust`).
The Python worker was removed; the script refuses `STANDALONE_WORKER=python`.
Running the base file by itself, without the overlay, is not a supported shape:
the overlay carries the worker's command, config and TLS trust. Where the
Rust worker cannot serve a configured toolkit, tool or built-in capability, the
chat says so on the reply (a compact notice naming what was left out and why).

### Operator quick start (no seeders)

The `standalone-stack.sh seed*` subcommands (`seed`, `seed-runtime`, `seed-llm`,
`seed-index`) are E2E and local-development conveniences, not required steps.
A fresh install reaches a working, logged-in stack with:

```bash
deploy/scripts/standalone-stack.sh certs
deploy/scripts/standalone-stack.sh build
deploy/scripts/standalone-stack.sh up
# log in through the browser, then configure from the UI
```

Everything a hand-written `INSERT` used to cover is now automatic on `up`:
schema bootstrap (`db-init`, `elitea-migrate`), the `agentstate` database and
the `vector` extension (`db-init`), the artifact bucket (`rustfs-bucket-init`),
RBAC roles and a per-user PAT and personal project (first-login provisioning
in `cmd/elitea-main`), and — since this fix — the worker's
`elitea_runtime.workload_sessions` authorization (`runtime-session-init`,
below). `standalone-stack.sh`'s own header comment carries the equivalent
E2E/dev run, with every seeder, for local development and CI.

The one bootstrap floor an operator still sets by hand is
`GATEWAY_EGRESS_ALLOWLIST` on the `elitea-llm-gateway` service: it is the
comma-separated `host:port` allowlist the gateway checks a saved credential's
`api_base` against before it will proxy to it
(`internal/config/config.go`, `internal/account/egress.go`), and it defaults
to the compose network's own mock/real LLM services. Add a private model
host (a self-hosted vLLM instance, for example) to it before saving a
credential that points there, or the gateway refuses the connection with what
reads as the model being down.

### `ELITEA_INITIAL_GLOBAL_ADMINS` — the first administrator

Every standalone/production-shaped compose file passes this variable through
to `elitea-main` (`v2auth.InitialGlobalAdminsFromEnv`,
`cmd/elitea-main/main.go`). It is read only as a fallback, when the
deployment's authentication configuration document has an empty
`identity.initial_global_admins` list — which is the case for
`deploy/runtime/auth.form.yml`, the standalone stack's document, on purpose:
Form is a structural requirement there, not the login path, and the document
is not where this stack names its administrator.

Set it to a comma-separated list of entries. Two forms are accepted today,
matching the federated login planes' stored (prefixed) provider references —
see `matchesInitialGlobalAdmin` in
`services/elitea-main/internal/api/v2/auth/first_login.go` for the exact rule:

- `oidc:<sub>` — the OIDC subject claim
- `saml:<nameid>` — the SAML NameID

`email:<verified address>` — matching the login's verified e-mail claim
instead of a provider-specific subject — is landing in a parallel branch.

The variable is empty by default in every compose file, so a fresh clone
stays unprivileged until an operator opts in.

### `runtime-session-init` — authorizing the worker automatically

The agent worker cannot start serving chat until a row exists in
`elitea_runtime.workload_sessions` naming its certificate identity;
`WorkloadSessionsRepository` has no process-local registration or fallback
allowlist by design, so nothing mints that row on its own. Helm automates
this with a pre-install/pre-upgrade hook Job
(`deploy/helm/elitea/templates/worker/runtime-session-job.yaml`, plus a
recurring renewal CronJob — nothing else re-stamps `expires_at`, so a
deployment left un-upgraded goes dark on a timer otherwise).

`docker-compose.standalone-full.yml` now runs the equivalent as a one-shot
`runtime-session-init` service, ordered before the worker with
`depends_on: condition: service_completed_successfully`. It runs
`deploy/runtime/provision-runtime-session.sh` — the same upsert-and-verify
shell script the Helm Job runs (extracting the worker's SPIFFE identity from
its certificate's SAN, waiting for the schema, upserting the row, then
re-checking it with the exact conjunction `VerifyActiveSession` applies) —
kept as a byte-for-byte mirror rather than a shared file, because charts here
stay self-contained artifacts independent of the monorepo layout they ship
from. Its session id, producer id, TTL and wait behavior are configurable
through `RUNTIME_WORKER_SESSION_ID`, `RUNTIME_WORKER_PRODUCER_ID`,
`RUNTIME_WORKER_SESSION_TTL`, `RUNTIME_WORKER_SESSION_WAIT_ATTEMPTS` and
`RUNTIME_WORKER_SESSION_WAIT_INTERVAL`, defaulting to the same values
`deploy/helm/elitea/values.yaml`'s `worker.runtime` and
`worker.runtimeSession` blocks default to.

`standalone-stack.sh seed-runtime` still exists as a manual fallback — a
database restored from a backup that predates this row, or a worker brought
up with `--no-deps` — but a normal `up` no longer needs it.

### elitea-vector and Qdrant (ADR-0031)

The stack runs a single-node Qdrant (`qdrant`, volume `standalone_qdrant_data`)
and one `elitea-vector`, the only Qdrant client. Neither is published to the
host. `elitea-vector` serves gRPC over mTLS on `elitea-vector:9470` and plain
HTTP health on `:9471`. It verifies each caller's project-bound token through
elitea-main's control listener (`elitea-main:9443`), which admits it as
`dns:elitea-vector` (`ELITEA_VECTOR_INTROSPECTION_CLIENTS`).

`standalone-stack.sh certs` runs `deploy/scripts/gen-vector-certs.sh` after the
runtime script. It writes `deploy/certs/vector/`: `vector.{crt,key}` (one DNS
SAN, `elitea-vector`, server and client use, signed by the runtime CA),
`main-client.{crt,key}` (one DNS SAN, `elitea-main`, client use, runtime CA),
a copy of `runtime-ca.crt`, and `qdrant-api-key`. It re-issues the certificates
when the runtime CA rotates, and never rotates the runtime tree itself.

`elitea-main` is also a CLIENT of `elitea-vector` (ADR-0031 decision 4): it
deletes a toolkit index's namespace when the index is deleted (and again from
its tombstone sweeper until the delete succeeds), and every namespace of a
project when the project is deprovisioned (the cleanup journal's `vector_data`
step, recorded on the journal row beside `deepwiki_data` / `inventory_data`).
That hop presents `main-client.crt` with no token; `elitea-vector` admits it as
the administrator `dns:elitea-main` (`ELITEA_VECTOR_ADMIN_IDENTITIES`), which
may call `Delete`, `DropProject`, `Count` and `ListIndexes` only. On
`elitea-main` the hop is `ELITEA_VECTOR_GRPC_TARGET` plus
`ELITEA_VECTOR_GRPC_CLIENT_CERT_FILE` / `_CLIENT_KEY_FILE` / `_CA_FILE`
(optionally `_SERVER_NAME`); without the target, deleted indexes keep their
vectors (tombstones stay pending) and deleted projects keep theirs. The client
material (and the DeepWiki / Inventory platform hops') is re-read when its
files change, so a renewed certificate or CA is used by the next connection
without a restart. Deleting a TOOLKIT tombstones every index_registry row of
the toolkit in the delete's own transaction; the sweeper deletes their
namespaces afterwards. The `vector_data` step is recorded by every replica that
indexes into the store (`ELITEA_INDEXING_RUNTIME=rust`), with or without the
client; a Python-indexing replica with a client only drains steps others
recorded. No replica closes a recorded step on its own configuration: without
a client the step stays pending, logged at Error on every run naming
`ELITEA_VECTOR_GRPC_TARGET`. The one way to close such steps without the store
is the operator's `ELITEA_VECTOR_CLEANUP_ABANDON=true` (note "vector cleanup
abandoned by operator", Warn per row), for a deployment that has genuinely
abandoned its vector store; beside a target it is refused at boot. A store that
refuses the certificate never closes the step either: it waits at the journal's
longest backoff, logged at Error, without delaying the retry of the row's other
steps.

### DeepWiki and Inventory — canned data, or the real engines

Both sub-applications run their Go host (`elitea-subapp-host`) reaching an
engine SIDECAR over a shared Unix socket (gRPC, `elitea.engine.v1`, no TLS),
and elitea-main reaches each host over mTLS gRPC
(`elitea.subapp.v1.ProviderService` on the host's platform port) — the socket hop this stack exists
to exercise, not just the Go half. DeepWiki's host runs `RUNNER=native`
and its sidecar is the Rust-native engine (`elitea-deepwiki-engine-native`,
with its migration service); Inventory's host runs `RUNNER=sidecar` (the host's
word for "dial the sidecar socket"; `legacy` is an accepted alias) and its sidecar is the Rust-native
`elitea-inventory-engine` (with its own `elitea-inventory-migrate` service).
Both sidecars serve their `fixture` runner, so `up` shows a populated wiki
and a populated Inventory graph with no repository and no model.

The way BACK is gRPC on elitea-main's platform listener (`https://elitea-main:9446`,
#1359): the hosts upload and read artifacts over
`elitea.runtime.v1.ArtifactObjectService`; the engines make model calls over
`elitea.llm.v1.ModelService`, read artifact folders over ArtifactObjectService,
and (Inventory) run their `investigate` source tools over
`elitea.runtime.v1.InternalToolService.InvokeToolkit`. All of them present the
sub-application callback certificate (`DNS:elitea-subapp-callback`) that
`runtime-material` installs (engines: `standalone_runtime_subapp`, uid 10001;
hosts: `standalone_runtime_subapp_host`, uid 65532). No provider calls
elitea-main on 8080, and the old `ELITEA_<APP>_CALLBACK_BASE_URL` is refused at
boot.
`DEEPWIKI_NATIVE_RUNNER=native` runs the real DeepWiki engine instead, and
`INVENTORY_ENGINE_RUNNER=native` the real Inventory engine (graph in the
stack's PostgreSQL; it clones repositories itself, admitting the hosts in
`INVENTORY_GIT_ALLOWLIST`, default `github.com,*.github.com`).

Inventory's fixture graph (six entities, two source toolkits, five
relations) is the SAME one the Go sub-application host's own fixture runner
serves on the E2E stack
(`conformance/provider/fixtures/inventory/spi/graph.json` — see
`services/elitea-inventory-engine/README.md` for the three fixture runners and
the goldens that keep them from drifting). `INVENTORY_FIXTURES=/fixtures/inventory`
points the `elitea-inventory-engine` service at the bind-mounted copy of
that directory instead of the image's packaged one, for iterating on the
fixture data without a rebuild:

```bash
INVENTORY_FIXTURES=/fixtures/inventory deploy/scripts/standalone-stack.sh up
```

`INVENTORY_RUNNER=fixture` is a separate switch on the Go host itself
(`elitea-inventory`, not the engine sidecar): it bypasses the sidecar
entirely and serves the Go runner's own copy of the same graph. Useful for
isolating which half of the hop you are looking at; not needed for a normal
demo now that the sidecar's fixture is populated by default.

### Upgrade notes

**One OS family for every container (2026-10).** Every image this repository
builds, and every helper container it runs, is on Debian 13 (trixie):
distroless `*-debian13` runtimes, `*-trixie` builders, `debian:trixie-slim`
helpers. NATS runs the `scratch` image `nats:2.12.0` (no OS), with a
`nats-health` sidecar for its compose health check. Two documented
exceptions (owner decisions, 2026-10-06):

- the short-lived NATS bootstrap Job (`elitea-nats-bootstrap`) keeps `natsio/nats-box`, which NATS
  publishes on Alpine only;
- the nginx image, `elitea-web`, stays on
  `nginx:stable-alpine`. Its image scan is blocking, and every Debian
  userland carries HIGH findings with no fixed version (measured
  2026-10-06: `debian:trixie-slim` 43, `nginx:stable-trixie` 67, none
  fixable), where Alpine scans clean.

**Debian 13 PostgreSQL image (2026-10).** The `postgres` service moved from
`pgvector/pgvector:0.8.1-pg18` (Debian 12) to `pgvector/pgvector:0.8.1-pg18-trixie`,
and later (#1359) to plain `postgres:18`, the same major on the same Debian 13:
nothing needs pgvector any more, and that second move rebuilds nothing.
The PostgreSQL major is the same, so the `standalone_pg_data` volume is reused
in place. The C library changed (glibc 2.36 to 2.41), and with it the collation
rules that ordered the existing text indexes. PostgreSQL logs this as
`database "<name>" has a collation version mismatch`.

`standalone-stack.sh up` repairs it. It starts `postgres` alone, then runs
`pg-collation-repair` before the rest of the stack starts. For each database
where `datcollversion` differs from `pg_database_collation_actual_version(oid)`,
the repair runs `REINDEX DATABASE <db>` and then
`ALTER DATABASE <db> REFRESH COLLATION VERSION`. The step is idempotent, and on
a fresh volume it reports "nothing to reindex". To run it alone, against a
stack that is already up:

```bash
deploy/scripts/standalone-stack.sh pg-collation-repair
```

REINDEX holds locks while it runs, and its time grows with the size of the
indexes, so on a large volume run it before traffic arrives.

The kind cluster (`deploy/kind/`) is not affected: its PostgreSQL uses an
`emptyDir`, so a new image always starts on a fresh `initdb`. The Helm chart
deploys no PostgreSQL of its own; an operator-run database is the operator's
upgrade.

## Composition decision (issue #240)

`deploy/helm/elitea-platform/` used to be an empty `.gitkeep` — an umbrella
chart that was scaffolded and never built. It has been **removed**. The single
composition mechanism is `deploy/argocd/app-of-apps.yaml`, which renders every
Application in `deploy/argocd/applications/` and syncs them in sync-wave order.
Two mechanisms would mean two places to add a service and two answers to "what
is deployed"; there is now one.

```bash
kubectl apply -f deploy/argocd/app-of-apps.yaml
```

`kubectl apply -f deploy/argocd/` reaches only that file — kubectl does not
recurse — which is the intended behaviour: the children are created by ArgoCD.

`deploy/argocd/examples/gke/` is a copyable layout for an operator's own GitOps
repository on GKE: a root, one `elitea` Application that pulls the published
OCI chart with `values-gke.yaml` and externalSecrets on, and the bootstrap
objects applied once by hand (the OCI repository registration, a
ClusterSecretStore on Google Secret Manager). The root above never renders it;
the `argocd` job in `helm-lint.yml` validates its Applications against the
same schema. The embedded docs page "Deploy on GKE with Argo CD" walks it.

The root syncs nothing usable on its own. Two values have no chart default and
cannot get one, and the platform chart refuses to render without them. Read
[Values an operator supplies](#values-an-operator-supplies-and-where-each-one-goes-475)
first.

## Chart × service × status

The platform is ONE chart and ONE Application. It used to be eight charts and
six Applications; they synced independently, nothing ordered them, and each
carried its own copy of the database secret name, the NATS URL and the Redis
address. Those copies had already drifted apart.

| Chart (`deploy/helm/`) | ArgoCD Application | Wave | Namespace | Status |
|---|---|---|---|---|
| `elitea` | `applications/elitea.yaml` | 0 | `elitea` | **The platform, one release.** elitea-main and its migration Job, elitea-web, the scheduler, the LLM gateway, the agent worker, the OTel collector, the `dbInit` Job, the vector store (elitea-vector and Qdrant), the DeepWiki and Inventory provider services, and NATS JetStream with its bootstrap Job: the upstream NATS chart 1.3.9 is a `Chart.lock` dependency, built by `deploy/helm/elitea/build-deps.sh` from a clone and carried by the published chart (`nats.enabled`, on by default; `natsBootstrap.*`; HA with `values-nats-ha.yaml`). The upstream qdrant chart 1.19.2 is a second one the same way (`qdrant.enabled`, on by default, StatefulSet `elitea-vectordb`; HA with `values-qdrant-ha.yaml`). The sandbox-runtime installer is a third dependency, off by default (`sandboxRuntime.enabled`; k3s and EKS turn it on, GKE and AKS leave it off). |
| `elitea-sandbox-runtime` | none (a dependency of `elitea`, or installed on purpose) | — | its own, privileged (`elitea-sandbox-runtime`) | **Node installer** for the cloud executor (ADR-0034): pinned gVisor on the labelled sandbox nodes of EKS or k3s, plus the `gvisor` RuntimeClass. Normally enabled through `elitea`'s `sandboxRuntime`; still published standalone. GKE Sandbox and AKS Pod Sandboxing need none. See its [README](helm/elitea-sandbox-runtime/README.md) and the runbook [Cloud executor on Kubernetes](../apps/elitea-docs/src/content/docs/deployment/cloud-executor-kubernetes.mdx). |

The `nats` and `nats-bootstrap` charts are retired and no longer published;
docs/UPGRADING.md ("One chart: NATS bundled") moves an install from the three
Applications to the one.

Components of the `elitea` chart are switched by `<component>.enabled`, and
`deploy/helm/elitea/values.yaml` holds every one of them. Ordering inside the
platform is Helm hook ordering plus sync waves inside the one Application: the
migration runs `pre-install,pre-upgrade` (PreSync) and blocks the release
until it finishes, the workload-session Job follows it, then the NATS server,
its certificates and the `elitea-nats-bootstrap` Job (a Sync hook) run in wave
-10, the vector store in -5, the platform in 0 and the worker in 1. The
bootstrap Job creates the runtime command bus's JetStream streams and durable
consumers (docs/runtime-command-bus.md). With the Helm CLI the bootstrap is a
`post-install,post-upgrade` hook, so a FIRST install must not use `--wait`. A failed migration aborts the release, and the previous pods
keep serving.

Two charts, and that is all of them: `helm lint`, the template matrix and
`publish.yml` each read `deploy/helm/*/Chart.yaml`, so a fourth chart fails CI
until somebody templates and publishes it.

Every published image has a chart component. `ghcr.io/elitea-ng/elitea-ui`,
the old UI that ran only in compose, went with the `apps/elitea-ui` submodule;
`elitea-web` (the `web` component) serves the UI everywhere. The legacy indexer
was the other image deployed nowhere; issue #339 deleted the service, so
it is no longer built or published either. The Go runtime plane serves index
ingest through the agent worker, on the same command stream.

DeepWiki, Inventory, the runtime plane, the worker and elitea-vector with
the bundled Qdrant are ON by default (S10), and each is ONE switch:
`deepwiki.enabled`, `inventory.enabled`, `main.runtime.enabled`,
`worker.enabled`, `vector.enabled` (with `qdrant.enabled`, the upstream
qdrant subchart; `qdrant.enabled=false` beside `vector.enabled` is
bring-your-own Qdrant at `vector.qdrant.external.url`). The chart derives
elitea-main's side from the provider's block: `ELITEA_DEEPWIKI_ENABLED` and
`ELITEA_INVENTORY_ENABLED`, the git allowlists (copied from
`deepwiki.env` / `inventory.env`), the client-certificate paths and mounts,
the `ELITEA_VECTOR_*` target and material, and the platform gRPC targets. An
explicit `main.env` value that agrees is kept; one that disagrees fails the
render and says which switch to set. DeepWiki (ADR-0022) calls back only over
gRPC on elitea-main's platform listener, for its artifacts and models (#1359
U5; there is no callback origin any more, and
`ELITEA_DEEPWIKI_CALLBACK_BASE_URL` is refused), presenting
`deepwiki.callbackClient`, which cert-manager issues from the
`elitea-runtime-ca` issuer by default. elitea-main reaches the provider over
gRPC, `elitea.subapp.v1.ProviderService`, at
`ELITEA_DEEPWIKI_PLATFORM_GRPC_TARGET` (the old `ELITEA_DEEPWIKI_BASE_URL` is
refused, #1359); elitea-main is the only door to it. Turning one feature off
while another needs it (the runtime plane under DeepWiki, say) fails the render
with one message that lists every disagreement, because the container's own
refusal is a CrashLoopBackOff somebody has to go read logs for.

Two things about DeepWiki are worth knowing before you deploy it. The engine
sidecar is the Rust-native engine (`elitea-deepwiki-engine-native`), and its
default `native` runner keeps every index in PostgreSQL, so the chart
refuses to render without an `ELITEA_DEEPWIKI_DATABASE_URL` secret
(`deepwiki.secrets` or `postgresql.existingSecret`); the same image runs the
migrate Job. And `ELITEA_DEEPWIKI_GIT_ALLOWLIST` is read by BOTH halves and is fail-closed on
both: the facade checks it before opening the vault, the provider before
building a clone URL, and two values that disagree mean an invocation that
starts and then fails.

The `worker` component runs `elitea-worker-rust`, the only agent worker: the
Python worker was removed (#1312), and the chart refuses `worker.implementation`
set to anything but `rust`. `worker.indexingRuntime` is `rust`, the only indexing runtime (`python` fails
the render). With index ingest dispatch on and the worker enabled it needs
`vector.enabled=true` (the default; its Qdrant API key is the Secret
`elitea-qdrant-api`, key `api-key`) or
`worker.runtime.vectorTarget`; anything missing fails the render and is named. A
`main.env.ELITEA_INDEXING_RUNTIME` that disagrees with `worker.indexingRuntime`
fails the render too. `worker.runtime.agentModelCheckpointRecovery` and
`agentNodeRecovery` stay `false` by default until the pod-replacement proofs in
`services/elitea-worker-rust/docs/recovery-guarantees.md` (ruling D1) pass.
`deploy/helm/tests/render-worker.sh` and `render-indexing-runtime.sh` hold the
worker's rendered contract.

## Values an operator supplies, and where each one goes (#475)

Read this before the first sync. A reader of the committed files alone can say
where every value comes from, and this table is that answer.

`deploy/argocd/applications/elitea.yaml` states its values in one
`spec.source.helm` block. Nothing reaches the release from anywhere else.

| Value | Where it comes from | Who supplies it |
|---|---|---|
| Everything with a default | `deploy/helm/elitea/values.yaml`, named in `spec.source.helm.valueFiles` | the chart |
| `postgresql.existingSecret`, `postgresql.key` | `spec.source.helm.parameters` | the chart states a default; change it to your Secret |
| `llmGateway.env.GATEWAY_SELF_LLM_ORIGINS` | `spec.source.helm.parameters`, **empty in git** | **the operator** |
| `llmGateway.egressPosture` | `spec.source.helm.parameters`, **empty in git** | **the operator** |
| the database password itself | the Kubernetes Secret that `postgresql.existingSecret` names | **the operator**, out of band |
| the runtime material (CA, certificates, signing keyring, spool key) | the Kubernetes Secrets that `main.runtime.material.secretName` and `worker.materialSecretName` name (the NATS client certificates come from cert-manager) | **the operator**, out of band — see [`runtime/README.md`](runtime/README.md) |

**The two empty parameters are fields, not defaults.** Neither can get a chart
default: both name addresses that only the operator knows, and a guessed origin
would guard a name nobody uses and read as armed. The chart REFUSES to render
while either is empty, so a sync of the committed file reports SyncFailed and
names the field. It does not install a gateway with a disarmed guard.

`GATEWAY_SELF_LLM_ORIGINS` lists HTTP `/llm` origins only: the public one and
`http://elitea-main:8080/llm/v1`. Leave elitea-main's platform listener
(`https://elitea-main:9446`) out. The worker and the DeepWiki/Inventory engines
reach the model pipeline there over gRPC (`elitea.llm.v1.ModelService`, #1359
U2), which is not an origin a credential's `api_base` can name: an HTTP call to
it fails the TLS handshake (gRPC-only, runtime-CA client certificate required)
and cannot loop.

Fill them in your own GitOps copy of the Application, or with:

```bash
argocd app set elitea \
  -p llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.example.com/llm/v1 \
  -p llmGateway.egressPosture=public-unrestricted \
  -p 'networkPolicies.clusterCIDRs={10.244.0.0/16,10.96.0.0/12}' \
  -p 'networkPolicies.egressPeers.postgresql.to[0].ipBlock.cidr=10.20.0.5/32'
```

The last two are the cluster's own pod and Service ranges and the database's
address, which the worker's and the LLM gateway's egress NetworkPolicies need
(docs/upgrading/2026-11-23-2951-worker-egress-network-policy.md).

**No secret goes in a parameter.** A Helm parameter is rendered into a
ConfigMap, which anybody with `get` on the namespace can read. The database
DSN carries a password, so the chart takes a Secret NAME and every component
that reads the database reads that one Secret. Prove it after a change:

```bash
deploy/helm/elitea/build-deps.sh   # once per clone: the chart's dependencies
helm template elitea deploy/helm/elitea --api-versions cert-manager.io/v1 \
  -f deploy/helm/elitea/values.yaml \
  --set-string postgresql.existingSecret=elitea-main-db \
  --set-string postgresql.key=database-url \
  --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1 \
  --set-string llmGateway.egressPosture=public-unrestricted \
  --set 'networkPolicies.clusterCIDRs={10.244.0.0/16,10.96.0.0/12}' \
  --set 'networkPolicies.egressPeers.postgresql.to[0].ipBlock.cidr=10.20.0.5/32' \
  | grep -A4 'name: DATABASE_URL'
```

`deploy/helm/tests/render-bf0-2b.sh` makes the same assertion in CI. It reads
the parameters out of the Application, renders the chart from them, and reads
DATABASE_URL back out of the manifest, so an Application that stops supplying
its values fails there.

### The first global administrator (`identity.initial_global_admins`)

A fresh database holds one administrator, `dev@elitea.ai`. That account has no
password on a single-sign-on deployment, so it cannot sign in. Name your own
account instead.

Supply the list in ONE of two places. The authentication configuration document
wins when the deployment has one:

- `main.authConfig...identity.initial_global_admins` — a YAML list.
- `main.env.ELITEA_INITIAL_GLOBAL_ADMINS` — a comma-separated string. Use this
  on a single-sign-on-only deployment, which carries no document.

**An entry takes one of three shapes.** Since v1.39.0 the list applies to OIDC
and to SAML logins alike.

| Shape | Matches |
|---|---|
| `oidc:<sub>` | the OIDC subject, as the database stores it |
| `saml:<nameid>` | the SAML NameID, as the database stores it |
| `email:<address>` | a VERIFIED e-mail address, case-insensitive |

A reference may also be written bare, with no `oidc:` / `saml:` namespace. The
namespaced spelling is what the database holds, so prefer it.

**Read your own reference without a database session.** Sign in once, then call
the endpoint the application already serves:

```bash
curl -s -H "Cookie: elitea_session=<your session>" \
  https://elitea.example.com/api/v2/social/author | jq .provider_refs
```

`provider_refs` holds the exact values this list accepts. Before this endpoint
carried the field, an operator on Azure AD or Okta had no other way to learn it:
their OIDC `sub` is an opaque identifier that nobody can know before the first
sign-in, so the procedure was a `SELECT provider_ref FROM
auth_core__user_provider` against the production database.

**`email:` needs a stated verification.** It matches an OIDC login whose
id_token carries `"email_verified": true`, and nothing else. A provider that
OMITS the claim cannot be matched by an address — use `oidc:<sub>` there.
`OIDC_REQUIRE_EMAIL_VERIFIED` does not change this: that variable gates account
ADOPTION by address, not account creation, so it states nothing about a first
login. SAML carries no verified-address statement at all, so a SAML deployment
names its administrator by `saml:<nameid>`, which is often the address already.
An identity provider that merely asserts an address can never assert its way
into the administration role.

**The grant is one-shot per account.** Somebody who already holds ANY
administration-mode role is left exactly as you left them, so a demotion is
never undone by the next sign-in. An account that holds none still receives the
grant, so the normal recovery works: add the entry, restart the pod, sign in
again. Only `dev@elitea.ai` is seeded with an administration-mode role, and only
in a fresh database.

**A malformed entry warns and is ignored.** The pod logs how many entries are
reference-shaped and how many are address-shaped, and warns about the rest, so a
misspelling is visible at boot rather than at somebody's first sign-in.

## Outbound e-mail — the SMTP variables are bootstrap defaults (gap G7)

`SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `SMTP_TLS`,
`EMAIL_FROM`, `EMAIL_REPLY_TO` and `PUBLIC_BASE_URL` are the DEFAULT layer.
They are not the whole configuration any more.

The relay is administered at **Console → E-mail** (`/console/email`, also the
Configuration page's "E-mail" section). That page writes the `email` section of
`centry.platform_config` and seals the SMTP password in the platform vault's
hidden bucket. `internal/emailsettings` merges the two layers FIELD BY FIELD on
every send, with the database winning.

Three consequences for an operator:

1. **A change in the console needs no restart.** The merge runs per message, so
   a corrected relay host reaches the next invitation. Nothing in this chart has
   to be re-synced.
2. **A chart may ship some of these and leave the rest to the console.** A
   deployment that sets `EMAIL_FROM` and `PUBLIC_BASE_URL` and lets an
   administrator name the relay is a normal install. The pod no longer refuses
   to start on a partial set — completeness is decided on the merged document at
   send time, and an incomplete merge reports `invitation_delivered: false` with
   the field to fix. A value that is WRONG still refuses to start.
3. **The password belongs in the vault or in the Secret, never in a chart
   parameter.** A Helm parameter renders into a ConfigMap. `SMTP_PASSWORD` is in
   the `secrets:` block for that reason, and the console's own password goes to
   the vault, not to a `platform_config` row.

`ELITEA_EMAIL_SUPPRESS: "true"` still renders every message and sends none — the
setting for a shadow or staging deployment. It outranks the console: a
suppressed deployment reports nothing as delivered however the relay is
configured.

Check what a running deployment resolved. The route is gated on
`platform.operations.view` in administration mode, so send an administrator session
cookie, or a personal access token that carries administration rights (a new
token carries none; see docs/upgrading/2026-11-23-2506-credential-decides-administration-set.md):

```bash
curl -s -H "Authorization: Bearer $ADMIN_PAT" \
  https://elitea.example.com/api/v2/console/email/console | jq
# .settings  — what the console stored
# .effective — the merged document the next message uses
# .sources   — per field: "database" | "environment" | "unset"
# .configured / .reason — whether a message can be sent, and if not, which field to set
```

## Distribution — the charts are published to GHCR as OCI artifacts

Every chart in the table above is packaged and pushed on each release (and
each nightly or dev pre-release, at its own version) by the `chart` job in
`.github/workflows/publish.yml`, next to the images. A merge publishes nothing:
a release is dispatched (`gh workflow run publish.yml --ref main -f channel=release`).

```
oci://ghcr.io/elitea-ng/charts/<chart>
```

Install without cloning this repository:

```bash
helm install elitea oci://ghcr.io/elitea-ng/charts/elitea --version 1.2.3
```

Four properties of the published artifact that the in-repo chart does not have:

- **`--version` is required in practice.** There is no `latest` chart tag, and
  there will not be one: an OCI chart reference resolves by SemVer, so a
  non-SemVer tag is a foot-gun for every tool that enumerates the repository.
  The in-repo `Chart.yaml` files all stay at the placeholder `0.1.0`; only the
  packaged artifact carries a release number.
- **`image.tag` defaults to the chart version** for the `elitea` chart, whose
  images this repository publishes. The in-repo default is `"latest"` with
  `pullPolicy: IfNotPresent`, which means a node holding an older cached
  `latest` layer keeps serving it — the release job stamps the tag at package
  time so the published chart cannot install that way.
- **`appVersion` tracks the platform release** for that same chart. The
  bundled NATS dependency keeps its deliberate upstream pins (chart 1.3.9,
  the `nats` and `natsio/nats-box` images), because a platform release number
  means nothing to those images' registries.
- **Charts are cosign-signed**, keyless, exactly as the images are:

  ```bash
  cosign verify ghcr.io/elitea-ng/charts/elitea:1.2.3 \
    --certificate-identity-regexp '^https://github.com/elitea-ng/elitea-platform/' \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
  ```

The job runs after the images are pushed and signed, so a chart never reaches
the registry referencing a tag that does not exist yet. If any part of a
release fails, the rollback job deletes the pushed charts along with the
images.

## Capability flags — what a Helm install serves (#382)

`cmd/elitea-main` gates whole capabilities on environment variables. Each
variable makes the composition root build a dependency, and the router
registers a route group only when that dependency exists.

The chart used to set **none** of them. So the same image served the standalone
configuration on compose and served none of it on Kubernetes — the platform
could run without the legacy runtime on compose and could not on Kubernetes, which is the
deployment target. `deploy/helm/elitea/values.yaml` now carries every flag
under `main.env`, and `deploy/helm/elitea/values-standalone.yaml` is the values
file whose capability set matches `docker-compose.standalone-full.yml`.

| Flag | Default install | `values-standalone.yaml` | Prerequisite |
|---|---|---|---|
| `ELITEA_ARTIFACTS_ENABLED` | on | on | object storage configured |
| `ELITEA_CONFIGURATIONS_ENABLED` | **derived** | **on** | any authentication **and** `ELITEA_AI_PROJECT_ID` (empty keeps the plane off) |
| `ELITEA_PROJECT_INFO_ENABLED` | off | **on** | production authentication |
| `ELITEA_AI_PROJECT_ID` | empty | **set** | empty means the first project; to name another, set `platform.aiProjectId` (a GUID of a project that exists), not this key |
| `ELITEA_CONFIGURATIONS_MUTATION_ENABLED` | off | off | `ELITEA_CONFIGURATIONS_ENABLED` **and** `runtime.enabled` — read below |
| `ELITEA_INDEX_TYPES_ENABLED` | off | **on** | production authentication |
| `ELITEA_APPLICATION_SKILLS_ENABLED` | off | **on** | production authentication |
| `ELITEA_EVENTS_NATS_URL` | **derived** from `natsClient` (`tls://`) | derived | the bundled NATS (or yours), with JetStream and the bootstrap's assets; main presents its own client certificate (`natsClient.tls`, #1076) |
| `ADMIN_UI_STATIC_DIR` | **set** | set | the image ships the bundle at it |
| `ELITEA_RUNTIME_ENABLED` and its block | off | **on** | production authentication **and** runtime material — read below |

No flag stays off in **both** files any more.

### `ELITEA_CONFIGURATIONS_ENABLED` follows the deployment

This flag no longer ships a literal value. `values.yaml` leaves it **empty**,
and `templates/main/_helpers.tpl` renders `"true"` for an install that has both
prerequisites the chart can see:

1. **Any authentication.** `fileConfig.authConfig` (the Form document) **or**
   `env.OIDC_ISSUER_URL` (the single-sign-on plane, which a SAML or typed
   identity provider composes through).
2. **`env.ELITEA_AI_PROJECT_ID`.** Set, the chart turns the plane on. Empty,
   the plane stays off unless you state `"true"`; the public project is then the
   first project, whose GUID the upgrade job stores in the database.

State `"true"` or `"false"` under `main.env` to decide it yourself. A stated
value always wins.

**An OIDC-only install gets the configuration plane.** It could not before.
`cmd/elitea-main` tested the FormGraph, and only `ELITEA_AUTH_CONFIG_FILE`
builds one, so an install with real corporate single sign-on was refused every
credential route, the whole model catalogue and the project vector store —
however real its SSO. Each LLM setup step then fell back to
`deploy/scripts/seed-llm-api.py` or hand-written SQL. The composition root now
asks `productionAuthenticationComposed`: a reader of the caller's credential
plus a `PrincipalValidator`. The OIDC session plane carries both.

A deployment with **no** authentication is still refused, in the chart and in
the binary. That is the shape a default `values.yaml` describes, which is why
the default install still renders the flag `"false"`.

### `values-auth-minimal.yaml` — the cheapest install that can seed itself

`values-standalone.yaml` turns the whole capability set on, the runtime plane
included, and that plane costs a second Secret of certificates and signing keys,
a worker, and a dispatch bus with consumer groups.

The last step of a fresh install that still needed hand-written SQL is smaller
than that: seeding an LLM credential and the model catalogue. It needs
`ELITEA_CONFIGURATIONS_ENABLED` and nothing else — that flag composes the
configuration write path, and that path decides `status_ok` in the request
(#457), which is what makes a saved credential visible to the gateway.

`deploy/helm/elitea/values-auth-minimal.yaml` is that shape:
`fileConfig.authConfig`, **no runtime plane**, and
`ELITEA_CONFIGURATIONS_ENABLED` + the public project (`platform.aiProjectId`)
on top. Production Form authentication keeps its sign-in state (sessions,
login transactions, attempt windows) in PostgreSQL (elitea-main shared
migration 0153), so the database is its only dependency.

Two things it does **not** change:

- No default for the flags it does not name. `values.yaml` still ships
  `ELITEA_PROJECT_INFO_ENABLED`, `ELITEA_INDEX_TYPES_ENABLED` and
  `ELITEA_APPLICATION_SKILLS_ENABLED` as `"false"`.
- Not the mutation flag. It is deliberately absent, which leaves `"false"` in
  force — read the section below for why that flag is a separate cutover.

It is also no longer the **only** way to reach the configuration write path.
An OIDC-only install reaches it by naming `env.ELITEA_AI_PROJECT_ID`, with no
Form document at all. This file stays the recipe for an
install that wants the Form plane itself, and it says so with
`ELITEA_FORM_LOGIN_ENABLED: "true"`: Form (local username/password) sign-in is
OFF by default in `values.yaml`, and with it off the users file is read and
ignored. See `docs/UPGRADING.md`.

`deploy/scripts/standalone-stack.sh seed-llm` writes its rows through that
route now (`deploy/scripts/seed-llm-api.py`), not with `INSERT`. Two database
calls survive, both named in `SEED_LLM_SQL_EXCEPTIONS` in that script, and the
subcommand checks its own command trace against that list before it exits.

Two used to. Each answered a body that only one of the two shipped clients
could read, so the flag could not be turned on without breaking the other. Both
were fixed the same way — ONE body carrying BOTH key sets, projected from the
same rows, so the halves cannot disagree:

- `ELITEA_APPLICATION_SKILLS_ENABLED` (#395). The attached-skills read answers
  the published `SkillsList` keys (`items`, `total`, `page`, `page_size`,
  `total_pages`) that `apps/elitea-web` reads, beside the legacy keys (`skills`,
  `max_skills`) that `apps/elitea-ui` reads.
- `ELITEA_INDEX_TYPES_ENABLED` (#394). The index-types read answers the
  published `DocumentLoadersResponse` keys (`items`, `total`) beside the legacy
  keys (`document_types`, `image_types`, `code_types`). Every entry of `items`
  names one category and lists that category's extensions, so the two halves
  are the same pinned SDK snapshot read twice.

Both are off in a default install only because the capability needs production
authentication, which a default install does not build — the same reason
`ELITEA_PROJECT_INFO_ENABLED` is off there. Both still test the FormGraph in
`cmd/elitea-main`; only `ELITEA_CONFIGURATIONS_ENABLED` was moved to the
credential-plane predicate, because it is the one that blocks a fresh install
from seeding its own LLM configuration.

Turning the skills flag off again is a safe rollback: `internal/api/router.go`
serves the same path from the skills handler, with the same rows in the same
published envelope. Turning the index-types flag off is **not** free. The
toolkits handler answers that path instead, and it **refuses** — `501` with
`{"code": "index_types_not_available"}`. It used to answer `200` with a static
six-loader list that no data backs; the refusal is the honest form of the same
gap, because a client can see it, and `501` is classified as final by
`apps/elitea-web` so the screen does not retry it. A default install therefore
still ships that gap, but no longer disguises it as an answer.

`ELITEA_PROJECT_INFO_ENABLED` behaves the same way when off: the prototype
`elitea_core` handler answers `501` with
`{"code": "project_info_not_available"}` rather than `200` with a null
`icon_meta` and no `teammates_count`. Project-icon SELECTION is unaffected by
the flag — the `PUT .../project-info` write and the `project_icon` upload,
listing and delete are served by the `elitea_core` handler in every install,
and they now write to and read from the object store and the tenant
`configuration` row for real. Uploaded project icons need an object store
(`STORAGE_BACKEND` / `STORAGE_CONTAINER`); without one those three routes
answer `501` `icon_storage_not_configured`.

### Why `ELITEA_CONFIGURATIONS_MUTATION_ENABLED` stays off

This row used to record the prerequisite as "needs the retired LiteLLM
lifecycle facade". That reason is gone. The configuration lifecycle takes no
LLM transport at all now — read the comment at the end of
`services/elitea-main/cmd/elitea-main/configurations_config.go` and the one at
the composition site in `cmd/elitea-main/main.go`. Issue #460 records the stale
row.

The flag stays off for two reasons that are true today.

1. **Its real prerequisites are larger than the flag.** The chart refuses the
   flag without `ELITEA_CONFIGURATIONS_ENABLED="true"` and without
   `runtime.enabled=true`, because the write routes dispatch a
   configuration-validation command. `values.yaml` has neither, so the default
   install cannot set the flag at all.
2. **The flag is not what makes a saved credential usable.** The flag composes
   a second write route, and that route wins the path when both are composed —
   see `TestConfigurationWriteRouteWinnerDependsOnTheMutationComposition` in
   `services/elitea-main/internal/api`. It is a different request contract from
   the one `apps/elitea-web` sends today, and its lifecycle reconciler writes
   `configuration.status_ok` asynchronously. The compatibility route that every
   install serves now writes `status_ok` itself, in the request, from the same
   admission decision the lifecycle uses (issue #457). Turning the flag on is
   therefore a separate cutover with its own web-client work, not a remedy for
   an invisible credential.

Prerequisites are checked while the chart renders, not when the pod starts. A
values file that turns a capability on without what it needs fails
`helm template` with a message naming the field and the Go source that would
otherwise refuse at boot. `deploy/helm/tests/render-capabilities.sh` asserts
all of this against the rendered YAML, and it reads the required
runtime names out of `internal/runtimecomposition/config.go`, so a newly
required name fails the gate until the chart renders it.

### The runtime plane, and how its material arrives

The runtime plane is agent execution, the execution-events stream, index
ingest, index scheduling and configuration validation. It is **all-or-nothing**:
`internal/runtimecomposition/config.go` requires about thirty names at once and
refuses to start on a partial set. The chart exposes the whole block under
`runtime:` and refuses a partial one at render time.

#### SSE stream admission caps (issue #963)

The execution-events stream endpoint admits a bounded number of open SSE
streams per main replica. The cap is process-local by design: the durable
repository stays authoritative, and the cap only bounds how many open
streams this process holds. The chart renders the caps from `runtime.sse`:

| values key | environment variable | default |
| --- | --- | --- |
| `runtime.sse.maxStreams` | `ELITEA_RUNTIME_SSE_MAX_STREAMS` | 16 |
| `runtime.sse.maxStreamsPerPrincipal` | `ELITEA_RUNTIME_SSE_MAX_STREAMS_PER_PRINCIPAL` | 4 |
| `runtime.sse.maxStreamsPerProject` | `ELITEA_RUNTIME_SSE_MAX_STREAMS_PER_PROJECT` | 8 |

The cluster admits `maxStreams x replicas` streams at once. Measured on the
standalone stack on 2026-09-20, one replica holds 16 streams at about 2 CPU.
A deployment that serves 1000 concurrent agent flows needs about 1000 live
streams. At the 16 cap that is 63 replicas. Raising `maxStreams` to 32 needs
about 32 replicas, and 1000 needs one.

The other side of that math is the Postgres connection budget. Each main
replica opens its own pools, and 63 replicas do not fit a stock
`max_connections` of 100. That budget is the scope of issue #964.

A per-principal or per-project value above `maxStreams` fails `helm
template`, and the same check fails the process at boot.

#### Stream limits of the private runtime listeners (ADR-0074)

Main serves the worker over three private gRPC listeners. Each limits the
streams that one connection may run at the same moment. A worker keeps one
connection per listener and streams one run per Output stream, so the Output
limit must cover the worker's `delivery_max_concurrency`.

| values key | environment variable | default |
| --- | --- | --- |
| `main.runtime.grpc.outputMaxStreams` | `ELITEA_RUNTIME_GRPC_OUTPUT_MAX_STREAMS` | 32 |
| `main.runtime.grpc.controlMaxStreams` | `ELITEA_RUNTIME_GRPC_CONTROL_MAX_STREAMS` | 32 |
| `main.runtime.grpc.contentMaxStreams` | `ELITEA_RUNTIME_GRPC_CONTENT_MAX_STREAMS` | 16 |

Each value is a whole number from 1 to 256. `helm template` refuses a value
outside the range, a worker delivery cap above the Output limit, and limits
whose frames (each stream can hold one 64 KiB request) exceed a quarter of
`main.resources.requests.memory`. The chart gives the worker the same Output
limit as `output_max_streams`; the worker refuses to start when
`delivery_max_concurrency` is above it. A connection that reaches its age (30
minutes) gets GOAWAY and its running streams finish; new calls use a new
connection.

#### The agent worker's delivery cap and replica sizing (issue #967)

Each worker replica runs `delivery_max_concurrency` deliveries at once.
The standalone stack and the chart start at 2. This change raises both
to 32. The cap is configuration, not CPU.

Two caps bound the same delivery in series. The serve loop admits
`delivery_max_concurrency` deliveries at once. Each delivery then runs
its agent in the synchronous SDK pool, which admits
`sync_max_in_flight` calls at once on `sync_max_workers` threads. The
lower cap wins. The chart raises all three together, and the comment
above `worker.runtime.limits` names the coupling. Raise one without the
others, and the unraised cap becomes the limit.

The sizing formula is:

    worker count = ceil(concurrent flows / delivery_max_concurrency)

One worker's rate is `cap / flow duration`. Measured on the standalone
stack on 2026-09-20 with the 2.5 s mock echo flow:

| configuration | measured | formula |
| --- | --- | --- |
| 1 worker, cap 2 | 0.78 flows/s | 0.80 flows/s |
| 3 workers, cap 2 | 2.15 flows/s | 2.40 flows/s |

The formula reproduces both runs within 20%. A deployment that serves
1000 concurrent flows needs `1000 / 32`, so about 32 workers at the
raised cap. At the cap of 2 it needed 500.

Two CI tests pin the caps at 32 on every run of the worker suite.
`test_serve_loop_sustains_the_configured_delivery_cap` proves the serve
loop runs 32 deliveries at once.
`test_sync_pool_sustains_the_configured_in_flight_bound` proves the
synchronous pool holds 32 in-flight calls.

The cap is not free. Each active delivery holds a claim, a spool
directory and one SDK thread. The chart sizes the pod for 32 at once:
`worker.resources` requests 2 CPU and 4 Gi, and limits 8 CPU and 16 Gi.
The measured worker CPU was about 0.4 at cap 2.

`nats_fetch_batch` stays at 4. A worker pulls only for its free delivery
slots plus at most those 4 of prefetch, and a pull returns on its first
message, so commands it cannot start stay in the stream for another replica.
The KEDA `nats-jetstream` scaler reads `num_pending + num_ack_pending` of the
worker's durable (KEDA v2.10 through v2.21, `getMaxMsgLag`): commands waiting
AND commands a replica holds. `lagThreshold` therefore defaults to one
replica's `delivery_max_concurrency` (32), and the chart refuses a value
above `delivery_max_concurrency + nats_fetch_batch`; `activationLagThreshold`
is 1. The scaler reads the NATS chart's HEADLESS service on 8222: on the HA
cluster it must reach the consumer leader's `/jsz`, and its fallback when
servers advertise no client URLs is `<server_name>.<endpoint host>`, a pod
DNS name only the headless service has.

The default `maxReplicas` of 10 caps a KEDA fleet at 320 concurrent flows.
A manual fleet has no such ceiling. Raise `maxReplicas` when you serve more.

Its material — the signing key, the verification keyring and the three
listener keypairs with their CA — comes from a **plain Kubernetes
Secret**. Set `runtime.material.secretName`, and give the Secret one key for
each of these names, which are the names `deploy/scripts/gen-runtime-certs.sh`
writes:

```
runtime-ca.crt                command-signing-key.pem
command-signing-keyring.json
control-server.crt   control-server.key
output-server.crt    output-server.key
content-server.crt   content-server.key
```

The three server certificates must carry the Service DNS name, because the
agent worker dials all three listeners through this chart's Service.

#### Why an init container copies the Secret (issue #404)

The runtime reads every one of those files through
`internal/security/securefile`, which refuses a path that resolves through a
symlink and requires **owner bits only** on private material. A Kubernetes
Secret volume gives neither:

- mounted whole, it is a symlink farm, so every path resolves through `..data/`
  and `securefile` refuses it;
- mounted per file with `subPath`, the files are real but owned by `root`,
  while this pod runs as nonroot — and the only modes that let a nonroot
  process read a root-owned file (`0440` with `fsGroup`, or `0444`) carry the
  group or other bits that `securefile` rejects.

So the chart adds an init container, `runtime-material`. It runs the **same
image** as the service, and therefore the **same user**. It copies each Secret
key into a memory-backed `emptyDir` at mode `0600`, and it removes anything in
that directory that the Secret does not carry. Every file it writes belongs to
the user that then reads it, and no `securefile` rule changes. The compose
stack answers the same problem in the same way; read
`deploy/runtime/install-material.sh`.

The init container then reads every installed file back through `securefile`,
with the same permission profile that the service applies. **A missing Secret
key stops the pod in the init container, with a message**, rather than in a
restart loop of the service.

The service container never mounts the Secret. It sees only the copies.

Two settings go with it:

- `runtime.material.secretDefaultMode` (default `0440`) is the mode the kubelet
  gives each Secret key. The init container has to read them, and the kubelet
  owns them as root. The pod sets `main.podSecurityContext.fsGroup` (default
  `65532`, issue #3463), so the group read bit reaches this pod's user. Those
  bits apply inside this pod's own mount namespace; the copies that the
  service reads are owner-only. If your admission policy forbids an
  `fsGroup`, set it to `null` and this mode to `0444`. The chart refuses a
  mode that the pod could not read.
- `runtime.material.sizeLimit` (default `8Mi`) bounds the `emptyDir`.

`runtime.material.volume` remains, for a deployment whose material is
**already** real, owner-owned files at `runtime.material.mountPath` — a CSI
secret driver, for example. It is mutually exclusive with `secretName`, and it
renders no init container. Exactly one of the two is required.

Set `runtime.enabled: false` if you have no material yet. Everything else above
still works without it, and it is the larger half of the gap.

### The authentication material (issue #444)

Production authentication reads **three more files** through the same
`securefile`: the browser-attempt key, the PAT signing key and the Form users
JSON. `runtime.enabled` requires production authentication, so every Kubernetes
install of the runtime plane needs them.

The authentication document is `elitea.auth.form.v2`. It has **no `redis`
block**: the Form sign-in state (sessions, one-time login transactions, attempt
windows) is in PostgreSQL, in the `elitea_auth` tables of elitea-main shared
migration 0153, and elitea-scheduler's `authstateretention` sweep removes the
expired rows. The attempt key is `credentials.attempt_key_file`. The chart, the
init container and elitea-main all refuse a v1 document.

Their paths are **not** chart values. They come from the authentication
configuration document, which is the operator's. So the chart could not know
them, rendered no volume for them, and no Kubernetes install could start from
the chart alone.

**Put the document in the chart.** `fileConfig.authConfig.document` takes the
whole authentication configuration. The chart then renders the ConfigMap for
you, reads the three paths out of it, and refuses — while it renders — a path
that `fileConfig.authConfig.material.mountPath` cannot serve.
`fileConfig.authConfig.configMapName` still points at a ConfigMap you provision
yourself, and the two are mutually exclusive. With the external ConfigMap the
chart cannot read the paths, so only the init container can check them.

The three files arrive in a **plain Kubernetes Secret**, named by
`fileConfig.authConfig.material.secretName`. **Its keys are yours, not the
chart's**: each key is the last component of one of the three paths in the
document. A Secret that still carries the retired `redis-auth-password` and
Redis CA keys installs: the init container copies them and nothing reads them.
Delete them when convenient. Unlike the runtime material, no script fixes those names.

The mechanism is the one issue #404 built, and there is only one copy of it —
`internal/security/materialinstall`. The init container `auth-material` runs the
same image and the same user as the service, copies each Secret key into a
memory-backed `emptyDir` at mode `0600`, removes anything the Secret does not
carry, and reads every file back through `securefile` before it exits.

One difference decides its arguments. The chart owns every runtime file name, so
`elitea-runtime-material` derives its whole destination from the ConfigMap. The
three authentication paths belong to the operator's document, so
`elitea-auth-material` **reads that document**: `-config` gives it the file the
service reads, and it derives the three paths and their directory from it.
`-mount` states what the pod mounts, and the command refuses a disagreement by
name.

`fileConfig.authConfig.material.mountPath` must differ from
`runtime.material.mountPath`, and the chart refuses one shared directory. Each
install container removes anything in its directory that its own Secret does not
carry, so one directory would make the two delete each other's files.

`fileConfig.authConfig.material.secretDefaultMode` and `.sizeLimit` behave
exactly like their `runtime.material` counterparts, and
`fileConfig.authConfig.material.volume` is the same alternative for a CSI secret
driver.

### The public project: set `platform.aiProjectId`, once

```yaml
platform:
  aiProjectId: "0b7c6f9e-2a4d-4d38-9a51-6f1d3c2b7e10"   # GUID of the project whose `shared = true` configurations everyone uses
```

The value is the **GUID** of the project, in lower case with dashes (ADR-0068).
There is no default and no project number any more. After a fresh install or an
upgrade, the operator reads the GUID and sets it:

```sql
SELECT id, name FROM centry.project ORDER BY name;
```

On an upgrade of a platform that named its project by number you may leave the
old number here for that one upgrade: the upgrade job translates it and stores
the GUID, and the log of elitea-main names it. The chart gives an old number to
elitea-main and to the upgrade job only. The LLM gateway and the SPA read the
value themselves, so they get nothing while it is a number. Put the GUID here
afterwards.

Three components need this id, and each one used to take its own copy:
`main.env.ELITEA_AI_PROJECT_ID`, `llmGateway.env.ELITEA_AI_PROJECT_ID` and the
SPA's `web.env.VITE_PUBLIC_PROJECT_ID`. `platform.aiProjectId` fills all three.

**Two copies that disagree produce no error.** elitea-main merges that project's
configurations into every other project's option lookups and the admin provider
surface WRITES a shared credential into the schema of that project; the gateway
RESOLVES shared credentials out of the same schema (issue #316); the SPA decides which project is
public with a third copy. When they differ, the credential is stored, listed and
reported healthy, and resolves for nobody — with every pod Ready and nothing
logged.

`helm template` now refuses a values file whose copies disagree, and elitea-main
refuses to start when the environment names two different projects. A values
file that still sets the component keys keeps working while the values agree.

It must name a project that EXISTS: the GUID becomes part of the PostgreSQL
schema name, so a GUID with no schema fails every credential read. It ships
**empty** for that reason: empty means the first project, whose GUID the upgrade job stores in the database for elitea-main and the gateway. Empty also matters for a default install: with
`ELITEA_CONFIGURATIONS_ENABLED` off, elitea-main refuses to start when
`ELITEA_AI_PROJECT_ID` is present at all. The SPA gets nothing when nothing
names a project.

The SPA no longer depends on its own copy for correctness. elitea-main publishes
the resolved id on `GET /api/v2/elitea_core/platform_settings/prompt_lib`
(`public_project_id`), and the browser prefers that; `VITE_PUBLIC_PROJECT_ID`
is the fallback for a deployment too old to send the key.

### `GATEWAY_EGRESS_ALLOWLIST` is the bootstrap floor, not the whole policy

`llmGateway.env.GATEWAY_EGRESS_ALLOWLIST` names the hosts a provider credential's
`api_base` may point at. It is the FLOOR. The gateway also reads
`egress_allowlist` rows from `gateway.governance_config`, and it enforces the
UNION of the two. Edit the rows at runtime in **Console → LLM Proxy →
Governance**; no chart edit and no pod restart are necessary.

An authored row can only ADD a destination. Nothing an admin authors withdraws a
host the chart named, because the chart and the console are different
authorities: a mistaken admin session must not cut the platform off from its own
provider, when the recovery would then need a database edit rather than a chart
rollback.

Set the environment variable for the hosts that must be reachable before anybody
can log in — the platform's own provider — and author the rest.

**One grammar serves both.** An entry is a host, a `host:port`, a `*.domain`
wildcard, or a CIDR block:

```
api.openai.com
*.openai.azure.com
vllm.ml.svc.cluster.local:8000
192.168.29.60:8000
192.168.29.0/24
```

**The first entry turns the restriction on.** With no entry in either source, a
credential may name any public host. Add one entry anywhere and every credential
must then match the list.

**A private endpoint needs its address named, not only its hostname.** bifrost's
SSRF-safe dialer refuses RFC 1918 and loopback destinations unless an entry
EXPLICITLY names a private address or block. A hostname alone does not unlock it:
the gateway never resolves a name to make this decision, because resolving a name
here and dialing it later is the DNS-rebinding race a name allowlist avoids. To
reach a self-hosted vLLM at `http://192.168.29.60:8000/v1`, name the address; to
reach one behind a name, name both:

```
vllm.ml.svc.cluster.local:8000
10.0.0.0/8
```

Link-local addresses (`169.254.0.0/16`, `fe80::/10`) stay refused whatever the
allowlist says. They carry the cloud instance-metadata endpoints.

**This changed in the G6 release.** The private-network exemption used to follow
from "is any allowlist configured", so an allowlist of public SaaS hosts relaxed
the dialer for the whole private network. It now follows from an entry naming a
private destination. An existing install that reaches a private endpoint through
a HOSTNAME must add that host's block or address.

`GET /governance/status` on the gateway reports the merged list, tagged by
source, and the admin **LLM Proxy → Status** tab shows the same report: what the
chart contributed, what governance contributed, what is in force, and whether a
private destination is reachable at all.

### `GATEWAY_NATS_URL` — budgets are stored without it and enforced only with it

Console → Budgets writes `gateway.project_budget` and `gateway.user_budget`.
The LLM gateway is what enforces those rows, and it enforces them through a
NATS JetStream counter. `GATEWAY_NATS_URL` names that cluster.

Leave it empty and the gateway starts, logs a warning, and serves `/llm` with
**no budget enforcement**. Nothing else changes shape:

- every budget write still answers 200;
- every limit still reads back exactly as it was authored;
- Settings → Usage still reports the period's accrued spend;
- and no call is ever refused.

That is the failure this key produces. An operator sets a ceiling, sees it on
the screen, and it stops nothing. Two surfaces report the real state:

- the gateway's `GET /governance/status`, proxied at
  `GET /api/v2/console/gateway/status`. Its `rate_limits_enforceable` is false
  exactly when the gateway holds no counter, and that counter is the one the
  budget path admits against too;
- Console → Budgets, which raises a warning banner from that field once any
  budget row exists.

`deploy/docker-compose.standalone-full.yml` runs **no NATS service** and leaves
`GATEWAY_NATS_URL` unset deliberately — see the comment above its
`elitea-llm-gateway` service. Budget authoring and the usage read are fully
exercisable there; budget enforcement is not, and the banner says so. Add a
JetStream service and set the key to exercise enforcement.

Spend accounting needs the gateway but not the counter: the accumulators the
Usage page reads are written by elitea-scheduler's write-back consumer from the
gateway's billing deltas.

## The Postgres pooler and the connection budget (#964)

`elitea-main` opens a connection pool on every replica. Without a pooler, each
replica's pools open straight at Postgres, so the read plane pins the server at
`max_connections` as replicas grow. The `pgbouncer` component stops that: every
main replica's pools share ONE server-side pool, so main's server-side cost is
one constant no matter how many replicas the HPA takes.

The pooler is a transaction-mode pooler on a non-Postgres port (`6432`), off by
default in the chart and ON in the standalone compose stack. The compose stack
mounts `deploy/runtime/pgbouncer.ini`; the chart renders the same settings from
the `pgbouncer` values block. Pointing `elitea-main`'s `DATABASE_URL` at the
pooler's service puts it in the path. The DSN stays in the operator's Secret,
so the DSN switch is the operator's one-line change.

### The connection math

Two numbers, one on each side of the pooler:

- **Client side, per replica.** `main.env.ELITEA_DATABASE_MAX_CONNS` bounds the
  connections ONE replica opens toward the pooler. The six runtime pools (seven with `vector.enabled`: the
  token-introspection pool, default 8, `ELITEA_RUNTIME_DB_VECTOR_INTROSPECTION_MAX_CONNS`) add
  their own `ELITEA_RUNTIME_DB_*_MAX_CONNS`. This is the per-replica number the
  operator tunes.
- **Server side, whole cluster.** `pgbouncer.poolSize` +
  `pgbouncer.reservePoolSize` is the shared server pool every replica draws
  from. The pooler never opens more than the two summed — the rendered
  `max_db_connections` is their sum — so the server cost stays one constant as
  replicas scale.

The migration Job, the `dbInit` Job, the LLM gateway and the one-shots keep
direct connections by design. Their connections are what
`postgresql.reservedConnections` covers.

`elitea-main.validateConnectionBudget` enforces both sides at render time. With
`pgbouncer.enabled` set, the check splits into the two terms above: the
server-side pool plus reserve must fit under `postgresql.maxConnections` minus
`reservedConnections`, and the client-side pools times the replica count must
fit under `pgbouncer.maxClientConn`. A half-configured pooler — enabled but
missing `database`, `postgresHost` or `credentialsSecretName` — refuses to
render, as does a budget that overruns either side.
`deploy/helm/tests/render-connection-budget.sh` asserts all of it.

### Measured on the standalone stack (2026-09-22)

The read plane is a hot authenticated GET (the conversations list) hammered from
inside the compose network. `pg_stat_activity` and the pooler's `SHOW POOLS`
ran throughout every run.

| configuration | vusers | RPS | p50 | Postgres connections | client waits | errors |
| --- | --- | --- | --- | --- | --- | --- |
| 1 main, pooler in path | 200 | 2936 | 64.5ms | steady ~31 | 0 | 0 |
| 3 main, pooler in path | 200 | 2855 | 65.7ms | peak 31 | 0 | 0 |
| 3 main, pooler in path | 400 | 2962 | 126.4ms | peak 31 | 0 | 0 |
| 3 main, no pooler | 400 | 3105 | 104.8ms | pinned 90/100 | — | 0 |

Three replicas through the pooler hold Postgres at ~31 connections — far under
`max_connections` of 100 — and keep the read RPS at the single-replica rate
(2855–2962 against 2936). The pooler's client wait queue (`cl_waiting`) stayed
at 0 in every run, so the shared pool, not Postgres, bounds the read plane.
Without the pooler the same three replicas pin the server at 90 of 100
connections. The next component to connect — usually a migration Job — then
fails with `sorry, too many clients already`.

## Scaling order with live workers (#968)

The agent worker consumes commands from the JetStream command bus. The worker
has no consumption-pause. Its only drain is SIGTERM. On SIGTERM the worker
stops intake and finishes in-flight work up to its 30 second shutdown
deadline.

It creates no shutdown ACK or NAK. Unfinished messages stay un-acked and are
redelivered after the consumer's 60s AckWait. Stopping the worker fleet loses
no durable work.
PostgreSQL stays the source of truth for execution state.

Recreating one `elitea-main` replica drops the execution streams that
replica holds. Client sessions must reconnect and replay. A worker execution
that crosses that drop risks a failed turn and a PENDING retry. The drain
order below stops a worker execution from crossing a main recreation.

### Scale-down and recreation: drain, recreate, restore

Run this order for every planned main scale-down or recreation with a live
worker fleet:

1. Stop worker consumption.
2. Recreate or scale the `elitea-main` replica.
3. Restore worker capacity.

```bash
# 1. Stop worker consumption. Idempotent. Prints each step.
deploy/scripts/drain-workers.sh drain

# 2. Recreate the main replica fleet, or scale it down and back up.
kubectl rollout restart deployment/elitea-main -n elitea
# or, to take the whole plane down:
# Suspend the HPA for the window.
# An active HPA owns spec.replicas and scales the plane back up.
# Restore the HPA after the plane is back.
kubectl scale deployment/elitea-main -n elitea --replicas=0
kubectl scale deployment/elitea-main -n elitea --replicas=2

# 3. Restore worker capacity.
deploy/scripts/drain-workers.sh restore
```

`drain` scales the worker Deployment to 0 and waits until no worker pod
remains. With KEDA enabled, it pauses the worker ScaledObject with
`autoscaling.keda.sh/paused=true` and
`autoscaling.keda.sh/paused-replicas="0"` instead. This stops KEDA from
rescaling the fleet during the main replica recreation.

`restore` removes the pause. A manual fleet returns to `worker.replicaCount`
(1 by default). A KEDA fleet resumes the ScaledObject, which holds the fleet
at `minReplicas`. Pass `--replicas N` to restore another count on a manual
fleet. Run `status` at any point to see the current state.

The kubectl sequence behind the drain order:

Lines marked `# script` run by `deploy/scripts/drain-workers.sh`. Lines
marked `# operator` run by the operator.

```bash
# manual fleet (no KEDA)
# script
kubectl scale deployment/elitea-worker -n elitea --replicas=0
# operator
kubectl rollout status deployment/elitea-main -n elitea
# script
kubectl scale deployment/elitea-worker -n elitea --replicas=1
# script
kubectl rollout status deployment/elitea-worker -n elitea

# KEDA fleet
# script
kubectl annotate scaledobject/elitea-worker -n elitea --overwrite \
  autoscaling.keda.sh/paused=true autoscaling.keda.sh/paused-replicas=0
# operator
kubectl rollout status deployment/elitea-main -n elitea
# script
kubectl annotate scaledobject/elitea-worker -n elitea \
  autoscaling.keda.sh/paused- autoscaling.keda.sh/paused-replicas-
```

The `elitea-main` HPA ships enabled: 2 to 10 replicas, 70% CPU and 80%
memory. An automatic scale-down drops execution streams mid-recreation,
exactly like a manual one. Raise the HPA floor to the current main replica
count before the drain order. The raised floor stops the HPA from scaling
down during the window:

```bash
# 3 stands for the current main replica count
kubectl patch hpa/elitea-main -n elitea --type merge \
  -p '{"spec":{"minReplicas":3}}'
```

Restore the floor after `deploy/scripts/drain-workers.sh restore`. A GitOps
deployment raises `main.autoscaling.minReplicas` in the Application values
instead.

### Scale-up: raise main first, then the workers

Adding a main replica adds stream capacity. It does not drop existing
streams. Raise `elitea-main` first. Raise the worker fleet when the consumer
lag needs it. An install without the pooler must read
[The Postgres pooler and the connection budget (#964)](#the-postgres-pooler-and-the-connection-budget-964)
before it raises the main replica count. With the pooler in the path, the
same scale-up stays within the connection budget.

```bash
# 1. Add a main replica.
kubectl scale deployment/elitea-main -n elitea --replicas=3

# 2. Raise worker capacity when the queue needs it.
kubectl scale deployment/elitea-worker -n elitea --replicas=2
```

A GitOps deployment changes `main.replicaCount` or `worker.replicaCount` in
the Application values instead. The order is the same.

## elitea-main performance settings (ADR-0075, ADR-0076)

Each setting below keeps today's behaviour at its default unless the
"default" column says otherwise.

| values key | environment variable | default | what it does |
| --- | --- | --- | --- |
| `main.admin.port` | `ELITEA_ADMIN_ADDR` (`:<port>`; `off` switches the listener off) | 8081 | The probes' listener: `/healthz`, `/readyz` and `/startupz` with a fixed body that names no dependency. On no Service and no Ingress; the NetworkPolicy admits `networkPolicies.probeFrom` to it. The kubelet's startup and readiness probes read it, so no probe starts the binary. |

| `main.autoscaling.behavior` | none (HPA `spec.behavior`) | `scaleDown.stabilizationWindowSeconds: 300` | A scale-down waits 300 s before it removes a pod, so a short drop in load does not rebuild pods the next wave needs. Scale-up is unchanged. `null` renders no behavior. Applies only with `main.autoscaling.enabled`. |
| `main.goMemLimitPercent` | `GOMEMLIMIT` (bytes, derived) | 0 (off); `values-gke.yaml` sets 85 | The Go soft memory limit as a percent of `main.resources.limits.memory` (Gi or Mi), so the collector works harder before the kernel's OOM killer acts. `GOMAXPROCS` is not set: Go reads the CPU limit itself. |
| `main.egressIdlePerHost` | `ELITEA_EGRESS_IDLE_PER_HOST` | 32 | Idle connections kept per destination host by the guarded outbound HTTP (model providers, MCP servers, webhooks). Go's own default is 2. A whole number from 1 to 4096; anything else stops the process at start. |
| `main.webEdgeIdlePerHost` | `ELITEA_WEBEDGE_IDLE_PER_HOST` | 256 | Idle connections the browser edge keeps to the web container (only when `web.enabled` is true). A page load asks for dozens of files at once, all for this one host. A whole number from 1 to 4096; anything else stops the process at start. |
| `notifications.sse.maxStreams` | `ELITEA_NOTIFICATION_SSE_MAX_STREAMS` | 64 | Notification streams one elitea-main pod keeps open. A cluster admits this times its replicas. A stream past the cap is refused with a 429 and the browser retries. |
| `notifications.sse.maxStreamsPerUser` | `ELITEA_NOTIFICATION_SSE_MAX_PER_USER` | 4 | Notification streams one person may hold open on one pod (browser tabs). Must not exceed `maxStreams`; the render and elitea-main at start both refuse it. |
| `main.ingress.streamAnnotations` | (Ingress annotations) | `{}` | Annotations for long responses on the standard Ingress (for ingress-nginx: `proxy-read-timeout`, `proxy-buffering: "off"`, `proxy-body-size`). `main.ingress.annotations` wins on a clash. Not used by the HTTPRoute. |
| `main.ingress.gateway.timeouts.request`, `.backendRequest` | (HTTPRoute `timeouts`) | unset | Request timeouts on the HTTPRoute rule, as durations such as `600s`. Unset renders nothing. |

Inside one request, elitea-main reads the caller's user row, the project row and
the project permissions once, and asks the router for the route once, however
many gates need them. Nothing is shared between requests, and a request that
writes (POST, PUT, PATCH, DELETE) reads again every time. JSON answers of 1 KiB
or more are gzip-compressed at level 1; smaller ones are not. A read that the
caller abandons (the request's context is cancelled) is answered `499`, logged
at debug level, and no longer counted as a server failure.

The PDF engine is compiled once the pod's first readiness check has run, no
longer in the same moment the process starts, so the first checks do not
compete with it for the pod's CPU limit. A failure of the compile still only
logs; the first PDF then compiles it.

The load balancer health check of an installation is that installation's own
setting. Point it at the public `/healthz` on port 8080: it is the only path
the public port answers to every caller. `/readyz` and `/startupz` on the
public port answer only a probe inside the container. The admin port is for
the kubelet and must not be exposed outside the cluster.

## What a Kubernetes install does NOT give you

Stated plainly, because the gap between compose and Helm is where deploys break:

- **No PostgreSQL.** No chart here provisions it. (No Redis is
  needed at all: `runtimeRedis` is removed and the chart refuses values that
  still set it; see `docs/UPGRADING.md`.) The migration hook fails against a cluster where PostgreSQL does not already
  exist or `postgresql.existingSecret` has not been pointed at it, and
  elitea-main stops at startup when the NATS named by `nats` (its
  `ELITEA_EVENTS_NATS_URL`) is unreachable, has no JetStream, or lacks the
  presence bucket the `elitea-nats-bootstrap` Job creates. NATS itself is
  bundled in the `elitea` chart (`nats.enabled`); it requires cert-manager
  (its own CA Issuer, #1076), and every NATS client presents a certificate
  from it.
  The table in [Values an operator supplies](#values-an-operator-supplies-and-where-each-one-goes-475)
  names both.
  The database itself may be **empty**. `elitea-migrate` embeds the legacy-era
  schema (`internal/infra/db/migrations/001_initial.sql`) and applies it first
  when the database does not carry it, then applies the shared and tenant
  histories. So the migration hook does build the schema, and nobody runs SQL
  by hand before the install (#556). One preparation stays outside it, because
  it needs a right the migrating role does not hold: `CREATE DATABASE` for the
  agent-state store. The `dbInit` Job does it, and it needs an administrator
  DSN. No `vector` extension: plain PostgreSQL is enough (#1359).
- **No browser edge by default, and no securityContext hardening.** The charts
  render neither an Ingress nor an HTTPRoute until `main.ingress.enabled` is
  on, so a default install leaves `elitea-web` and `elitea-main` reachable
  in-cluster only. Turning it on renders ONE `/` rule with elitea-main as the
  only backend, and that is the whole edge (#1359 P3): elitea-main redirects
  `/` to `/app/`, relays `/app` and `/docs` to elitea-web
  (`internal/api/webedge`, turned on by `ELITEA_WEB_UPSTREAM`, which the chart
  sets to the elitea-web Service whenever `web.enabled` is true) and keeps the
  MCP server (`/app/<project id>/mcp`) and its icon file servers under `/app`.
  No rule names elitea-web, and none needs a regular-expression path match.
  `deploy/gateway-api/httproute.yaml` is the same one-rule shape for a Gateway
  managed outside the release. `services/elitea-main/tests/deployedge/` drives
  the routing through the real router and holds the manifest to that shape
  (#568). elitea-main's startup and readiness probes are httpGets on its admin
  port (`main.admin.port`, `ELITEA_ADMIN_ADDR`, default 8081), which is on no
  Service and no Ingress and answers a fixed body that names no dependency;
  elitea-web's NetworkPolicy admits elitea-main only.
- **GKE Ingress.** `main.ingress.gke.enabled` (or `className: gce`) puts
  elitea-main behind the standard Google Cloud load balancer, optionally behind
  a proxy of your own: the Service gets `cloud.google.com/neg` and a
  `cloud.google.com/backend-config` binding on its `http` port, the chart
  renders a BackendConfig (timeout 3600 s so streams survive, connection
  draining, an HTTP `/healthz` check on 8080, optional Cloud Armor policy) and
  a FrontendConfig (HTTPS redirect, optional SSL policy), and
  `main.ingress.certManager` annotates the Ingress so cert-manager issues the
  `tls[].secretName` Secret (an external origin CA issuer included). Admit the
  load balancer's ranges `35.191.0.0/16` and `130.211.0.0/22` in
  `networkPolicies.main.ingressFrom`. elitea-main writes an SSE comment into
  every idle stream (chat, project events, notifications, `/llm`, MCP
  `tools/call`) at least every 40 seconds, so a proxy idle timeout of about 100
  seconds does not drop one.
- **One namespace for NATS and the platform.** The bundled NATS, its
  bootstrap and the platform are one release in one namespace. That is not a
  convenience: the NATS CA is a NAMESPACED cert-manager Issuer
  (`elitea-nats-ca`), and the platform's NATS client Certificates are issued
  by it, so they must live in its namespace (#1076); the chart refuses
  `natsClient.namespace` other than its own while `natsClient.tls.issuerRef`
  is a namespaced `Issuer`. It also means whoever may create Certificates or read Secrets in that namespace can
  mint a NATS identity — restrict both (`deploy/helm/elitea/NATS.md`, "Who
  can mint a NATS identity"). To run NATS elsewhere, set `nats.enabled:
  false`, back a `ClusterIssuer` with a CA used for NATS only, and point
  `natsClient.tls.issuerRef`, `natsClient.service` and `natsClient.namespace`
  at it; the bootstrap's identities follow (`natsBootstrap.tls.certificate.issuerRef`
  defaults to the client issuer).
  The mount itself is no longer missing. `LLM_GATEWAY_CLIENT_CERT` and its two
  siblings are *file paths* (`llmproxy.Config.ClientCertFile`), and issue #463
  moved them out of the `secrets:` block — where a `secretKeyRef` had been
  setting each variable to a PEM block instead of a path — without mounting
  anything at them, so every Kubernetes install with a gateway URL exited at
  boot. `fileConfig.llmGatewayClientMaterial` now mounts a Secret at the
  directory those paths live in, and the chart refuses, while it renders, a
  gateway URL with no material and a path the mount does not serve.
- **No secrets.** Every chart sources sensitive values from Kubernetes Secrets
  that must be provisioned out-of-band. `elitea-main`'s and the gateway's
  `GATEWAY_IDENTITY_SECRET` are `optional: false` — pods do not start without
  them, and the two sides must carry the **same** value. `SECRETS_MASTER_KEY`
  is `optional: false` for the same reason, described next.

## `SECRETS_MASTER_KEY` — one key for the whole stack

`elitea-main` and `elitea-llm-gateway` both read `centry.secrets_key`. Each one wraps a project key with `SECRETS_MASTER_KEY`
when it holds that value, and stores the project key in the clear when it does
not. Two services with two answers put two row formats in one table, and
neither can read what the other wrote. The legacy indexer was the third reader
until issue #339 deleted it, which is one fewer place for those two answers to
disagree.

So the rule is: **one stack, one value, given to every service that reads that
table.** Give it in the environment, never in a file. A committed default is a
second key source, and the one the legacy indexer used to ship is treated as
exposed (issue #418).

Set it to a base64url-encoded 32-byte Fernet key:

```bash
export SECRETS_MASTER_KEY=$(python3 -c \
  'import base64, os; print(base64.urlsafe_b64encode(os.urandom(32)).decode())')
```

### The three states

The variable has three states. They are not equivalent:

| State | What `elitea-main` and `elitea-llm-gateway` do | What is stored |
|---|---|---|
| Set, valid | Wraps each project vault key with the master key. | The key row is a Fernet token. |
| **Not set** | **Refuses to start**, unless `ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS=true` is set (throwaway local stacks only); then it starts and writes a **warning** to the log. `elitea-main` refuses the opt-out next to `OIDC_ISSUER_URL` or `ELITEA_AUTH_CONFIG_FILE` (#2958), and so does the chart. | With the opt-out, the key row is the project key **in the clear**. Anyone who can read the database can open every project secret. |
| **Set, malformed** | **Refuses to start.** The message names the variable. | Nothing. |

A malformed key stops the service on purpose (#412). Before that change the
service ignored the bad value and stored the keys unwrapped. An operator who
set the variable got plaintext storage, and no report of it.

A trailing newline is **not** malformed. Go and Python both ignore `\r` and
`\n` when they decode base64, so a key mounted from a file keeps working. A
stray space or tab **is** malformed.

### Which stack sets it

- `deploy/docker-compose.yml` requires the variable for elitea-main, and compose fails if you do not export it (#418).
- `docker-compose.staging.yml` requires it from your shell, and compose fails
  if you do not export it.
- The LLM gateway is given no vault key (#2974, #2975). The `elitea` chart
  refuses `SECRETS_MASTER_KEY` and `ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS` in
  `llmGateway.env` and `llmGateway.secrets`, and no compose stack passes
  either to the gateway (`deploy/helm/tests/render-gateway-master-key.sh`,
  `scripts/ci/check-gateway-no-master-key.mjs`).
- The `elitea` chart gives `elitea-main` the Secret reference `vault.masterKey`
  (by default Secret `elitea-llm-gateway-secrets`, key `secrets-master-key`;
  the Secret keeps its historical name), or
  `main.secrets.SECRETS_MASTER_KEY.secretName` / `.key` when set. The render
  fails when there is no source, and refuses the key as a plain `main.env`
  value.
- The E2E stack, `docker-compose.standalone-full.yml` and the kind stack get
  a generated key: the stack scripts make one per stack
  (`deploy/scripts/lib/stack-secrets.sh`, or a Secret for kind) together with
  the signing secrets, and keep it across restarts (#2958). Their seeds still
  write the fixed vault key rows in the clear, then wrap them with that key
  (`stack_wrap_seeded_vault_keys`). They no longer set the opt-out: each one
  signs in through OIDC or a Form auth document, and `elitea-main` refuses the
  opt-out there.

### Changing the key

To move to a new key, add it to the vault key ring under a new key id, make
it active, and run `elitea-main vault rotate` (elitea-main also runs it as the
`main.vault_rotation` routine): it moves every project key and every
credential sealed under the master key onto the new key id while the stack
serves. The steps are the "Vault key rotation runbook" in the deployment docs.

A deployment that ran without a key has project keys stored in the clear.
`elitea-main` checks this at start: with a key set, any such row stops the
start and names the script below. Convert them once with
[`scripts/rewrap-centry-vault.py`](scripts/rewrap-centry-vault.py)
`--to-key-file <file> --apply`, on a copy first. It reads the key from a file,
wraps only those rows and never rewrites the secret values.

## CI

`.github/workflows/helm-lint.yml` has three jobs:

1. **Helm Lint** — `helm lint` over every chart under `deploy/helm/`. New
   charts are picked up automatically. The job also runs
   `deploy/helm/tests/render-capabilities.sh`, because `helm lint` never reads
   the rendered environment: it stayed green for as long as the chart set no
   capability flag at all (#382). Two coverage checks live here
   rather than in the jobs they guard: every chart directory must appear in
   the **Helm Template** matrix below or be excluded by name with a reason,
   and every chart directory must appear in the `chart` matrix of
   `publish.yml`. A chart that no release publishes is a chart nobody outside
   this repository can install, and neither `helm lint` nor the template
   matrix would ever go red for it.
2. **Helm Template (per chart)** — `helm template` with the chart's values
   files, *and* a second pass with its non-default toggles (HPA, PVC, optional
   Services and probes, hook Jobs render zero objects otherwise, so a break in
   them would be invisible). `elitea` gets a third pass with
   `values-standalone.yaml`, which renders the runtime material Secret volume,
   the material init container and the three runtime listener ports that no
   other pass produces. Every pass is
   validated with `kubeconform -strict`. A new chart must be **added to this
   matrix** by hand.
3. **ArgoCD Applications** — `kubeconform -strict` against the real
   `argoproj.io` Application CRD schema, plus structural checks that no schema
   can make: a stray manifest directly in `deploy/argocd/` that the root never
   renders, a `spec.source.path` pointing at a chart that does not exist, a
   non-Application manifest in `applications/`, and a child with no sync-wave.
   The **Helm Lint** job adds the value check that no schema can make either
   (#475): every Application that syncs an in-repo chart must declare
   `spec.source.helm`, and the `elitea` Application must render from what it
   declares. An Application that declares nothing renders the chart from its
   own defaults, and the platform chart refuses those defaults.

Validation is `kubeconform`, **not** `kubectl apply --dry-run=client`, even
though the latter is what issue #240 asked for: that command needs API
discovery from a live cluster (`couldn't get current server API group list`)
and fails on a runner with no cluster, so it would gate nothing. kubeconform is
the offline equivalent and is strictly stronger — `-strict` rejects fields the
schema does not define, which client dry-run does not. Its schemas
are in [`helm/schemas`](helm/schemas/sources.json), so the check needs no
network. A kind with no schema there fails the check: add its file name to
`sources.json` and run `node scripts/ci/chart-schemas.mjs update`, which also
renews the files after you change a pinned version.
