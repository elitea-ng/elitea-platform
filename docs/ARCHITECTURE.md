# Elitea Platform — Architecture

## Overview

`elitea-platform` is the Go monorepo for the cloud-native replatforming of
the legacy runtime's main service (Python/Flask) to `elitea-main` (Go). It follows a service + shared
library structure managed with Go workspaces.

## Repository Layout

```
elitea-platform/
├── services/elitea-main/   # Main API service (replaces the legacy main service)
├── libs/go/                # Shared Go libraries
│   ├── authlib/            # Authentication primitives
│   ├── eventslib/          # Domain event types & publisher interface
│   ├── rpclib/             # Inter-service HTTP RPC helpers
│   └── observability/      # OTel SDK setup
├── libs/proto/             # Protobuf definitions (internal gRPC contracts)
├── deploy/                 # Kubernetes/Helm, docker-compose, ArgoCD
├── tools/scripts/          # Developer tooling
└── .github/workflows/      # CI pipelines
```

## Services

### elitea-main

Replaces the legacy main service: the central API gateway and domain logic service.

**Responsibilities:**
- HTTP API (chi router)
- Authentication / RBAC enforcement
- Domain logic: applications, conversations, predict, analytics, toolkits,
  publishing, admin, indexer integration
- Tenant-aware PostgreSQL access (schema-per-tenant)
- NATS (JetStream) for the runtime command bus, live updates and presence
- SSE streaming for long-running operations

**Ports:**
- `:8080` — HTTP API
- `/healthz` — liveness probe
- `/readyz` — readiness probe
- `/startupz` — startup probe

## Internal listeners and administration data

Administration data (provider, policy, identity and role data) is written
through elitea-main's public HTTP API only, where the authentication and
permission gates are (ADR-0059, decision 7, "Internal paths"). The scheduler
and the sub-application host read policy from PostgreSQL or receive it from
Main; none of their listeners writes administration data.

Each Go service keeps a reviewed allowlist of its internal listeners: every
gRPC method it serves and every internal HTTP route, with what the method
writes, what decides it and the caller identity it requires, plus every place
in the source that builds a listener or registers a gRPC service:

| Service | Allowlist |
|---------|-----------|
| elitea-main | `services/elitea-main/internal/transport/internal_listener_allowlist.txt` |
| elitea-scheduler | `services/elitea-scheduler/cmd/elitea-scheduler/internal_listener_allowlist.txt` |
| elitea-subapp-host | `services/elitea-subapp-host/internal/spi/internal_listener_allowlist.txt` |

A test beside each allowlist (run by `ci-go`) builds the service's internal
gRPC listeners through their real constructors and compares what
`grpc.Server.GetServiceInfo()` reports with the allowlist, and scans the
module's source for listener and registration sites (with how often each
occurs) and internal mux routes, both ways: a new method, service, listener
or internal route fails until it is reviewed. Test-helper packages are
skipped only when the allowlist names them, and no scanned file may import
one. The test also fails when:

- a method declared to change administration data is decided by anything
  other than Main's own route, run in process with the caller's bearer
  (`main-route`): an execution claim or a workload certificate never
  authorizes an administration write;
- an internal handler, or any package of the module it imports, names the
  `administration` permission mode (a `*ModeAdministration` or
  `*AdministrationMode` identifier, or the literal), outside the files the
  allowlist reviews by name (the constant's definition, the resolver, the
  public-route middleware, enrollment). Internal handlers resolve permissions
  for a principal they build from an execution claim (a synthetic
  `auth.User`), always in the default (project) mode; resolving the
  administration mode there would pick up that user's elevation from inside
  the cluster.

What a method writes and what decides it are declared by the reviewer of its
allowlist line; the test cannot prove them. It proves that every method was
reviewed, that a method declared `admin` is decided by Main's route and
listed below, and the administration-mode rule above.

A future internal RPC that changes administration data carries the principal
and the elevation id, Main makes the decision, and it follows ADR-0036 (gRPC
over mTLS, contract in `libs/proto`).

The LLM gateway and the Rust worker are outside the Go workspace. Each has its
own allowlist and its own listener test, run by its own CI job (ADR-0059 R1.9):

| Service | Allowlist | Test | CI job |
|---------|-----------|------|--------|
| elitea-llm-gateway | `services/elitea-llm-gateway/internal/grpcapi/internal_listener_allowlist.txt` | `internal/grpcapi/surface_allowlist_test.go`, `internal/server/surface_allowlist_test.go` | `ci-gateway` |
| elitea-worker-rust | `services/elitea-worker-rust/src/sandbox/internal_listener_allowlist.txt` | `src/sandbox/surface_allowlist_tests.rs` | `ci-rust` |

- **The gateway** uses a copy of the Go checks above. Its test builds the
  `GatewayService` listener through `grpcapi.NewServer` and compares
  `GetServiceInfo()` with the allowlist. It also scans the module's source for
  listener sites and the routes of the health and metrics mux. The HTTP twin
  walks the `/llm` chi router (`chi.Walk`), which only the `GatewayService`
  RPCs reach. The gateway reads provider credential rows, policy and model
  data from PostgreSQL. It reads no vault and holds no vault key: it receives
  the provider and guardrail secrets from elitea-main's
  `ProviderCredentialService` (a gRPC client call, issue #2974). Its calls
  write run and metering data only: the request log, budget counters and
  usage.
- **The worker** serves nothing in its default binary. The
  `elitea-sandbox-supervisor` binary serves `SandboxSupervisorService`,
  `BrowserSessionService` and `WorkspaceRunService`, one mTLS listener for
  each runtime profile. The test finds each tonic server module that the
  non-test source names, and the file that names it. It reads the routes of
  that server from the code that tonic generated, and compares each file and
  route with the allowlist. It also counts every
  listener and registration site in the non-test source. Each request carries
  a grant that Main signed for one run (`claim`). No method writes provider,
  policy, identity or role data.

Each allowlist line gives a reason: who calls the method and what it writes. A
fixture method, route or site that is not on the list makes each test fail.

The internal methods that can change administration data, and the caller
identity each requires (the test compares this table with the allowlists):

<!-- internal-admin-writes:begin -->
| Service | Listener | Method | Caller identity |
|---------|----------|--------|-----------------|
| elitea-main | platform | `/elitea.runtime.v1.InternalToolService/CallTool` | `ELITEA_INTERNAL_TOOL_SERVICE_CLIENTS` |
<!-- internal-admin-writes:end -->

`CallTool` runs `/app/{project}/mcp` in process with the caller's bearer: the
platform MCP tools include the project's configurations and secrets, so the
route's project-mode permission checks decide for the bearer's own principal.
The workload identity on the platform listener (`dns:` or `spiffe://`, from
`ELITEA_INTERNAL_TOOL_SERVICE_CLIENTS`: the agent worker, and the Inventory
engine's callback identity) only admits the call to the service.

### Provider credentials resolved by elitea-main

elitea-main serves `elitea.gateway.v1.ProviderCredentialService` on the
platform listener (issue #2973, contract
`libs/proto/elitea/gateway/v1/credential_resolver.proto`). Only the LLM
gateway may call it: the identities in
`ELITEA_PROVIDER_CREDENTIAL_SERVICE_CLIENTS` (the chart renders
`llmGateway.credentialClientIdentity`, default `dns:elitea-llm-gateway`). The
listener opens whenever that list names someone, also with the runtime plane
off. Its two methods read and write nothing else:

- `ResolveProviderCredentials` returns the secret-bearing fields (`api_key`,
  `aws_secret_access_key`, `vertex_credentials`) of the provider credential
  rows of one gateway call, or a typed refusal per row.
- `ResolveGuardrailSecret` returns one secret field of a guardrail detector,
  from the public project's vault.

Each call carries the credential grant (`x-elitea-credential-grant`) that
`GatewayClient` attached to the `GatewayService` call it serves: the caller's
project and user, a random call id, an expiry (the call's deadline, at
most 15 minutes) and the call's scope (issue #3501), MACed with a key that elitea-main derives from the active
vault master key through `internal/vaultseal` (HKDF, label
`elitea/gateway-credential-grant/v1`, a stateless label of the key
rotation). The
gateway never holds that key, so it cannot make a grant; the identity tuple,
whose key the gateway holds, authorizes nothing here. Main verifies the grant
under every key of the vault key ring, then re-reads each named row and its
`shared` flag itself and never takes a field value from the request. A row
resolves when it belongs to the grant's project, or to the public project and
is shared, or to the public project and a published model that the caller
may use links it (the gateway's model-owner rule). A row of any other project
is refused before it is read. The counter
`elitea.provider_credential.resolutions` carries only the outcome; a refused
grant is logged with its call id and reason, never material.

The call's scope narrows that set to the call (issue #3501,
`internal/gatewaygrant/scope.go`). The scope travels as its own token
beside the grant (metadata `x-elitea-credential-scope`; the gateway forwards
it in `grant_scope`). The token is MACed with the grant key under its own
domain label and names the grant's project and call id, so it cannot move
to another grant. The grant keeps its version 1 bytes. `GatewayClient` sets
the scope per route:

- A JSON model call (chat, completions, messages, responses, speech, count
  tokens, embeddings, image generation) binds the top-level `model` of the
  body, and a realtime session binds the `model` of its query. Main then
  resolves only a row that model can use
  (`internal/transport/credentialgrpc/call_rows.go`): the row the model's
  `ai_credentials` link names, or, when the link does not resolve, the rows
  of the provider its name's prefix names, plus the rows of every provider an
  enabled routing rule for the project can send the call to. The model is the
  caller's own model row or a published public model granted to the caller.
  A model the project does not have resolves nothing.
- A call that resolves no credential (the model list, a connection check,
  the provider model and voice lists, the metered calls) binds "none": Main
  resolves no row and no guardrail secret for it.
- The two multipart routes (image edits, transcriptions) stream their body
  past the edge, so `GatewayClient` cannot read the model first. They keep
  the project scope.

A grant without a token is refused (issue #3558; it read as project scope
until then), and so is a token that does not verify for its grant. A model
longer than 255 bytes, or with a control character, binds "none": the caller
writes the model, so a model that cannot be bound never widens the call. A
gateway that drops the token, or a hop that strips `grant_scope`, therefore
gets the call refused. Every supported upgrade path starts from a release
that carries the token (v7.11.0 and later), so the release that made the
token mandatory needs no rollout window. An old gateway still parses the
unchanged version 1 grant.
The gateway keys its cache by the token's binding, read without the MAC
(`credentialgrant.ParseBinding`); a token of another grant is refused before
any call.

The gateway is the only client (issue #2974). It selects the credential rows
of a call exactly as before (its own scope, the shared public rows, the
linked row, the self-reference guard, the egress gate and the workload
identity rule) and then makes ONE batched `ResolveProviderCredentials` call
for the rows that passed. A refused row is never sent. It connects to
`GATEWAY_CREDENTIAL_SERVICE_ADDR` (default `https://elitea-main:9446`) with a
runtime-CA client certificate whose SAN is `elitea-llm-gateway`
(`GATEWAY_CREDENTIAL_TLS_{CERT,KEY,CA}_FILE`; the chart mints it, and the
standalone compose stack mounts it from the runtime material). It forwards
the grant byte for byte. The gateway holds no vault key and has no code that
reads a vault (`internal/account/no_vault_key_test.go`).

The gateway keeps a short cache per replica: key (grant project, grant
binding, owner project, configuration id), TTL `GATEWAY_CREDENTIAL_CACHE_TTL`
(30 s by default, `0` disables it, at most 300 s) and never past the grant's
expiry. An entry is served only to a request whose verified project and grant
both name the project that fetched it, and whose grant has the same binding
(the same model, or the same project scope). A provider 401 or 403 on a key
drops its entries, and no refusal is cached. Concurrent misses of the same
rows for one project and binding share one call.

elitea-main also announces each committed credential change (issue #3515).
It publishes a content-free event on the core NATS subject
`elitea.credentials.v1.changed` after an `ai_credentials` row is updated or
deleted (`{"v":1,"owner_project_id":"<project GUID>","configuration_id":"ID"}`), and after a
project vault changes or is removed (`{"v":1,"owner_project_id":"<project GUID>"}`; a
project delete announces its vault after the commit). A change or delete of
a model row, and every governance write (a routing rule), is a models event
(`{"v":1,"owner_project_id":"<project GUID>","models":true}`): the gateway drops every row
entry cached for a model scope, of every project, because the rows a model
may use are decided from them. The event never holds a secret value or a
secret name. A drop moves a cache generation, and a fetch that read the
generation before the drop does not store its answer, so an event that
arrives while the old secret is in flight is not undone. The server checks
the publish permission after Main sent the event; Main counts a refusal
that its connection reports as `refused`. The MAIN account exports
this one subject to GATEWAY only; GATEWAY imports it unmapped, and only
`elitea-llm-gateway` may subscribe to it (`templates/nats/guards.yaml`,
`deploy/helm/elitea/NATS.md`). Each gateway replica drops every cached entry
of that row, or of every row of that owner. A vault event of the public
project also drops the guardrail secrets. A reconnect to NATS drops the whole
cache, because events can be lost while the connection is down. The events
are at most once, so the TTL stays the backstop. Main publishes on its
live-update connection (`ELITEA_EVENTS_NATS_URL`); without it, or without
`GATEWAY_NATS_URL` on the gateway, only the TTL applies. A secret change
therefore applies on the first request after the event, and in the worst case
after the TTL. A row that elitea-main refuses for the project is skipped when the
request names no model link; a row whose secret does not resolve fails the
call. The gateway refuses to start without its client certificate and reads
it again for each connection, so a renewed certificate applies without a
restart. When elitea-main does not answer (or answers
`Unimplemented`), the call fails with `credential_resolver_unavailable`
(502); a refused grant or row fails with `credential_not_permitted` (403).
There is no fallback source.

## Admin audit role use and tamper evidence

<a id="admin-audit-role-use-tamper-evidence"></a>

Every administration-mode row of `centry.audit_events` (a request during which
the permission resolver answered the `administration` mode for the caller)
records the capacity it was written in (ADR-0059 decision 8, story R1.4a,
shared migration 0268): `acting_roles` (the caller's standing administration
roles, from the resolution the request already made), `elevation_id`,
`credential_kind` (`session`, `form`, `sealed`, `token`, `native`, `run`,
`system`, `scim`, `mcp`; NULL when unknown, never a guess), `central_override`,
`reason_code`, `reason` and `reason_missing`, and (story R2.8a, shared migration
0275) `elevation_flagged`, the review mark of an action the action table flags
under an elevation.

**Tamper evidence (R1.4b, issue 2576, shared migration 0276).** The chain's
canonical form is versioned. `elitea_runtime.audit_events_chain_forms` records,
per partition, the first chain position hashed in each form version; a
position below every recorded one is form v1 (shared 0206, unchanged).
`centry.audit_event_canonical` dispatches on the chain position (never the row
id) to `centry.audit_event_canonical_v1`, `_v2`, `_v3` or `_v4`, and both the chain trigger
and the verifier call it, so old links verify under the form they were hashed
in. Form v3 (shared 0336) drops the email and adds `actor_label`; form v4 (shared 0399, ADR-0064) appends the eight columns of an agent's step (`via`, `mcp_client`, `tool`, `plan_id`, `approval_id`, `critical_apply`, `conversation_id`, `turn_id`). Form v2 appends `acting_roles`, `elevation_id`, `credential_kind`,
`central_override`, `reason_code`, `reason_missing` and `elevation_flagged`
to v1's columns: on a row chained from the cut-over they are covered by the
hash and guarded by the append-only trigger (which now compares the form the
row was hashed in). On a row chained before the cut-over they are still
outside its hash, as they always were. The reason **text** is never hashed
and never exported: only the code leaves the row. The same fields (without
the text) are in the `elitea.audit.v1` export's `details` of an
`admin_audit` event.

**Recorded erasure (ADR-0058 E11.1c, issue 2710, shared migration 0345).**
Forms v1 and v2 hash `user_email` and every form hashes `entity_name`, so a
deleted person's email could not leave an older row. The account delete
calls `centry.audit_events_erase_person` in its own transaction: it nulls
the person's `user_email` and any `entity_name` that holds the email under
the transaction-local setting `elitea.audit_erasure`, which the append-only
trigger admits for exactly those two columns turning NULL, and the trigger
writes an `elitea_runtime.audit_events_chain_erasures` row for each chained
row whose hashed content changed. The verifier (`internal/audit/chain.go`)
checks the link of such a row (its `prev_hash`, and the next row linking to
its stored hash) plus the record's `residual_hash` (sha256 of the canonical
form after the erasure, so another column changed later is a break), and
counts it as `erased`. The record's guard admits writes only from inside
the trigger (`pg_trigger_depth() > 1`). Addresses match as whole addresses,
and one held by another living account is not matched by value; a bulk
delete erases all its people in one scan (`audit_events_erase_people`). An active
`user` legal hold defers the erasure (`elitea_runtime.audit_events_erasure_pending`)
until the release of the last hold that names the person. Accounts deleted
without this path (before 0345, or by an old replica mid-rollout) are caught
up by elitea-scheduler's audit retention pass, which calls
`centry.audit_events_erase_orphans(batch)`: unheld people whose account is
gone and whose rows still store an address, erased through the same
function, one replica at a time under a non-waiting advisory lock.

## Admin audit coverage

<a id="admin-audit-coverage"></a>

Every administration mutation writes an admin audit row (ADR-0059,
Verification; story R1.7, issue 2511). The audit middleware
(`services/elitea-main/internal/api/middleware/audit.go`) still decides by path
prefix (`auditedSurfaces`), but the prefix list is no longer the proof: the
test `TestEveryAdministrationMutationWritesAnAuditRow`
(`services/elitea-main/internal/api/admin_mutation_audit_coverage_test.go`)
walks every write of the administration surface found by driving the composed
router (`internal/api/adminsurface`, every variant of the action table and the
Configuration sections), every write pair of the central override and every
write block of the separation matrix
(`internal/api/testdata/separation_matrix_writes.txt`). It drives each as a
caller who holds every administration permission and fails when the request
wrote no row, or wrote one without `acting_roles` or `credential_kind` (a
check that resolved with a detached context). A route mounted outside the
prefixes with an in-handler check, the shape a prefix list misses, fails it.

The reviewed exemption list is
`services/elitea-main/internal/api/testdata/admin_mutation_audit_exemptions.reviewed`:
one `METHOD pattern: reason` per line, each with a written reason, and an
entry that no longer matches a driven mutation fails the test. It is empty.
A handler that panics on an audited mutation still writes its row (status
500, or the status it had already written) before the panic reaches the
recoverer. The proof covers what the test can enumerate: the driven
administration surface (a route whose check the composed router cannot
reach is listed with a reason by the surface tests), the override pairs and
the matrix writes, on the success path.

## Shared Libraries

| Library | Purpose |
|---------|---------|
| `authlib` | API key verification, JWT validation, `Principal` type |
| `eventslib` | Typed domain events, `Publisher` interface |
| `rpclib` | Internal service-to-service HTTP clients |
| `observability` | OTel TracerProvider / MeterProvider bootstrap |

## Dependency Decisions

| Technology | Choice | Rationale |
|-----------|--------|-----------|
| HTTP Router | `go-chi/chi` | Lightweight, stdlib-compatible, excellent middleware ecosystem |
| PostgreSQL | `jackc/pgx/v5` | Best performance, native PostgreSQL protocol support |
| Messaging | `nats-io/nats.go` | NATS core + JetStream; replaced Redis (removed) |
| Tracing/Metrics | `go.opentelemetry.io/otel` | Vendor-neutral, CNCF standard |
| Query generation | `sqlc` | Type-safe SQL, no ORM overhead |

## Multi-Tenancy

Each tenant maps to a PostgreSQL schema. The `infra/db/tenant` package provides
a `Router` that sets `search_path` per request, routing queries to the correct
schema transparently.

## Migration Strategy

The migration from Python/Flask proceeds domain by domain:

1. Infrastructure layer (DB pool, NATS, health probes) — **done**
2. Auth middleware — in progress
3. Domain services (one per sprint)
4. Deprecate the legacy main service once all routes are validated in production

See the cloud-native migration plan for the full 24-week roadmap.
