# NATS JetStream — the platform's shared NATS

The elitea chart bundles it: the upstream nats chart (a pinned `Chart.lock`
dependency, `nats.enabled: true` by default) plus this chart's own security material
(`templates/nats/`) and the JetStream bootstrap Job (`templates/natsBootstrap/`,
`natsBootstrap`). `nats.enabled: false` keeps the bring-your-own-NATS contract:
point `natsClient` at your server, give it the same accounts and identities, and
run `natsBootstrap` against it (or create the assets yourself).

One NATS JetStream server (or 3-node cluster) serves these clients:

| Client | Uses |
|--------|------|
| `elitea-llm-gateway` | budget and rate-limit counters (`Nats-Incr`), write-behind deltas, the soft-alert cooldown KV, `budget.soft_alert` / ops events, security signals (`gateway.security.signal.v1.*`, ADR-0058), and elitea-main's credential change events (`elitea.credentials.v1.changed`, imported from `MAIN`, issue #3515) |
| `elitea-scheduler` | the `budget-writeback` durable consumer that drains the deltas into Postgres (from its own `SCHEDULER` account, through service imports) |
| `elitea-main` | the project SSE relay (`gateway.events.project.>`), canvas presence (KV + `canvas.editors` rosters), and the `security-signal-ingest` and `security-signal-volume-ingest` durable consumers that drain the gateway's security signals (from `MAIN`, through service imports) |
| `elitea-main-runtime` | elitea-main's runtime plane: PRODUCES the runtime command bus (`elitea.rt.v1.<route>.d.*`, `../../../docs/runtime-command-bus.md`) and the execution-replay wake-up |
| `elitea-worker` | the Rust and Python workers: CONSUME the command bus (pull, +WPI, ack, nak-with-delay) and record dead letters |
| `elitea-deepwiki`, `elitea-inventory` | the sub-application hosts' cancellation fan-out (#1359): core NATS on `elitea.subapp.<app>.cancel.<invocation>`, so a cancel that lands on one host replica stops the run on the replica that holds it |

and one owner: the `nats-bootstrap` hook Job (`templates/natsBootstrap/`), which
creates every asset, connecting to each plane's account as that account's own
bootstrap identity — including the command bus's streams and durable consumers
in `RUNTIME`, and its dead-letter bucket in `WORKER`.

## Security (#1076)

This chart ships ONE posture. There is no "security off" switch; the plaintext
posture is compose's (`deploy/docker-compose.yml`), and
`deploy/docker-compose.nats-secure.yml` runs this chart's rendered config in compose.

### Identity: mTLS with `verify_and_map`

* **A separate NATS CA.** `templates/ca.yaml` renders the cert-manager chain
  `Issuer elitea-nats-ca-selfsigned → Certificate elitea-nats-ca (isCA) →
  Issuer elitea-nats-ca`, namespaced in this release's namespace. It is NOT
  `elitea-internal-ca`, so a Certificate against the platform's internal
  issuer is not a NATS identity. That is ALL the separation buys — see "Who
  can mint a NATS identity" below. `nats.security.ca.create: false` +
  `nats.security.issuerRef` uses an issuer you run instead (it must sign NATS
  identities only).
* **Server certificate** (`templates/server-certificate.yaml`): the client
  port only — the Service names, `server auth`. The upstream config reloader
  picks up a renewal without a restart.
* **Route identity (HA)**: cluster routes do NOT trust the client CA. A
  separate ROUTE CA (`templates/ca.yaml`: `Certificate elitea-nats-route-ca` →
  `Issuer elitea-nats-route-ca`) signs one route certificate
  (`templates/nats/route-certificate.yaml`: `*.<release>-headless`, `server auth` +
  `client auth`), mounted at `/etc/nats-certs/cluster`, and the route TLS
  block verifies peers against that Secret's `ca.crt` (`values-nats-ha.yaml`
  `cluster.tls.merge.ca_file`). Before this, routes verified against the
  client CA, so any service's client certificate could join the cluster as a
  peer and see every account's traffic. `TestRoutesAcceptOnlyRouteCertificates`
  (`libs/go/natsconn/natstest`) starts a node from the HA profile's own
  cluster block and proves a client-CA certificate is refused on the route
  port while a route certificate joins. With `nats.security.ca.create: false`, set
  `nats.security.routeIssuerRef` to an issuer of a different CA than
  `nats.security.issuerRef` (the guards refuse the same one).
* **Client certificates** carry a URI SAN `spiffe://elitea.internal/nats/<identity>`.
  The server requires TLS, verifies the certificate against the NATS CA, and
  maps the SAN to a user (`verify_and_map`). A certificate without the SAN —
  for instance any other certificate from a shared CA — maps to nothing and is
  refused. There is no `no_auth_user` and no `allow_non_tls`.
  * `elitea-main`, `elitea-llm-gateway`, `elitea-scheduler`: issued by the
    chart (`natsClient.tls.*`, `templates/natsClient.yaml`), mounted at
    `/etc/elitea/nats-client`, read via `<PREFIX>_NATS_TLS_{CA,CERT,KEY}_FILE`
    (`ELITEA_EVENTS_` for main, `GATEWAY_` for gateway and scheduler).
  * `elitea-nats-bootstrap-{main,gateway,runtime,worker}`: one per account,
    and only for the length of an install. The bootstrap Job's init container
    creates the Certificates (`templates/natsBootstrap/issuer.yaml`,
    `files/nats-bootstrap-issue.sh`), owned by the Job, waits until each is
    Ready and hands the certificates to the bootstrap container in memory.
    The garbage collector deletes the Certificates with the Job, and each
    lives one hour. Nothing renews them, so the identities that may create
    streams and consumers stop working an hour after each install (the
    Secrets cert-manager leaves behind hold the expired certificate; run
    cert-manager with `--enable-certificate-owner-ref` to have them removed
    too, and each run deletes them before it issues). They may create and
    update their account's assets and nothing else — no identity may delete
    or purge a stream.
    The chart does not render these Certificates as hooks: Argo CD's health
    check reads the `Ready=False` that a new Certificate can carry for a
    moment before cert-manager sets `Issuing=True` as `Degraded`, and failed
    the sync on it.
  * The clients (`libs/go/natsconn`) re-read the files on every TLS handshake,
    so a cert-manager renewal is presented on the next reconnect. TLS 1.3 only.
* **URLs carry no credential**: `tls://elitea-nats.<ns>.svc.cluster.local:4222`
  in a ConfigMap is fine. The chart refuses `nats://`, and
  `user:pass@`/`token@`, in any NATS URL it renders.

The CA Issuer is namespaced, and the bundled server, its bootstrap and the
platform are one release in one namespace, so that holds by construction. The
chart refuses a `natsClient.namespace` other than the release's while its
issuer is a namespaced `Issuer`, because the client Certificates would never be
issued. To run NATS elsewhere (`nats.enabled: false`), back a `ClusterIssuer`
with a CA used for NATS only and point `natsClient.tls.issuerRef` (and with it
the bootstrap's identities, `natsBootstrap.tls.certificate.issuerRef` defaults
to it) at it.

### Who can mint a NATS identity

A NATS identity is a certificate the server's CA signed with the right URI
SAN. Three groups can get one:

1. **Anyone who may create a cert-manager `Certificate` or
   `CertificateRequest` in the NATS namespace.** The namespaced Issuer signs
   whatever such a request asks for — any service's identity, a bootstrap's
   (which may create streams), a server or route certificate. cert-manager's
   default approver approves every request.
2. **Anyone who may read Secrets in the NATS namespace.** The CA key is
   Secret `elitea-nats-ca` (and `elitea-nats-route-ca` in HA); with it a
   certificate is minted offline, and nothing in the cluster sees it.
3. **Anyone who may read a client's Secret** (`<component>-nats-client-tls`)
   holds that one identity until the certificate expires.

What narrows them:

* **RBAC.** Grant `create` on `certificates.cert-manager.io` and
  `certificaterequests.cert-manager.io`, and `get`/`list`/`watch` on
  `secrets`, in the NATS namespace to the deployer (Argo CD, Helm) and
  cluster operators only — not to workloads or to every namespace member.
  An admin role that already holds those verbs everywhere holds every NATS
  identity.
  The chart's one workload exception is the bootstrap Job's issuer
  (`elitea-nats-bootstrap-issuer`, `templates/natsBootstrap/issuer.yaml`). For as
  long as an install or sync runs, its Role may create Certificates. RBAC
  cannot limit that by name, so the Role covers any Certificate in the
  namespace. The ServiceAccount, Role and RoleBinding are hooks deleted when
  the phase ends. Only the Job's init container mounts the token, which
  expires in 10 minutes. The bootstrap container, which NATS admits, holds no
  token.
* **The bootstrap issuer's admission policy**
  (`natsBootstrap.tls.certificate.admissionPolicy`,
  `templates/natsBootstrap/issuer-policy.yaml`). It is a
  ValidatingAdmissionPolicy, Kubernetes 1.30+. For that ServiceAccount alone,
  it denies every Certificate except the four bootstrap identities exactly as
  rendered: name, Secret, common name, URI SAN, issuer, duration and `client
  auth`, with no other SAN and no CA. That leaves the issuer only what the
  chart renders. It is cluster-scoped, so it is off by default: `true` or
  `auto` turns it on where the deployer may create cluster-scoped objects.
* **approver-policy** (`nats.security.approverPolicy`, `templates/nats/approver-policy.yaml`).
  With [cert-manager approver-policy](https://cert-manager.io/docs/policy/approval/approver-policy/)
  installed and cert-manager's built-in approver disabled
  (`--controllers=*,-certificaterequests-approver`), the chart's
  `CertificateRequestPolicy` objects pin what each issuer signs: client
  identities only with exactly one of the permission table's URI SANs, `client
  auth`, no DNS names, no CA, at most `maxClientDuration`; the server
  certificate only for the Service names; the route certificate only for the
  headless names; the self-signed issuer only the two CA certificates. It
  stops arbitrary or CA certificates; it does NOT stop a permitted identity
  being requested by someone with `create` on Certificates — cert-manager's
  service account submits every request, so the policy cannot tell who asked.
  `enabled: auto` renders the policies when the API is served.
* **A CA key outside the namespace.** `nats.security.ca.create: false` with a
  `ClusterIssuer` (or an external issuer) whose key lives elsewhere removes
  group 2. Group 1 remains for any namespace that may reference that
  ClusterIssuer; pair it with approver-policy.

### Accounts: one per plane

`values.yaml` → `nats.config.merge.accounts`. Each plane is its own NATS
account — its own subject space and, where it owns assets, its own
JetStream — and every user is declared in exactly one. **Every account's sole
writer is its owner**: MAIN's assets are written by elitea-main alone,
GATEWAY's by the gateway alone (its bootstrap creates them and publishes no
data), RUNTIME's command streams by its producer (the workers only pull,
ack and nak them, from WORKER), WORKER's dead-letter bucket by the workers;
SCHEDULER and SUBAPP store nothing.

| Account | Identities | Assets |
|---|---|---|
| `MAIN` | `elitea-main`, `elitea-nats-bootstrap-main` | `ELITEA_CANVAS_PRESENCE`, `ELITEA_PLATFORM_MCP_REPLAY` (KV) |
| `GATEWAY` | `elitea-llm-gateway`, `elitea-nats-bootstrap-gateway` | `GATEWAY_BUDGET`, `GATEWAY_RATELIMIT`, `GATEWAY_BUDGET_DELTAS`, `GATEWAY_ALERT_COOLDOWN` (KV), `GATEWAY_SECURITY_SIGNALS`, `GATEWAY_SECURITY_SIGNALS_VOLUME` |
| `SCHEDULER` | `elitea-scheduler` | none — no JetStream, no bootstrap |
| `RUNTIME` | `elitea-main-runtime`, `elitea-nats-bootstrap-runtime` | the command bus: `ELITEA_RT_V1_{VALIDATE,AGENT,INDEX}` streams, their worker durables, the replay wake-up |
| `WORKER` | `elitea-worker`, `elitea-nats-bootstrap-worker` | `ELITEA_RT_V1_DEADLETTER` (KV) — and nothing else (`jetstream.max_streams: 1`) |
| `SUBAPP` | `elitea-deepwiki`, `elitea-inventory` | none — no JetStream, no bootstrap |

Why accounts and not only per-user permissions: a JetStream **push
consumer's deliver subject is not checked against its creator's publish
permissions** (nats-server `consumer.go`). In one shared account,
elitea-main's grant to create its presence watcher was enough to point a
consumer's deliveries at `gateway.budget.delta` and write into
`GATEWAY_BUDGET_DELTAS`, and a consumer-create grant on the deltas stream
could re-deliver spend deltas onto a project's SSE subject. Across accounts a
redirected delivery can only land inside its creator's own account, where the
other plane's streams do not exist. `TestSecuredRedirectedDeliveryStaysInMain`
(elitea-main) reproduces the attack against the rendered config and asserts
that nothing reaches `GATEWAY_BUDGET_DELTAS`.

Why the scheduler has an account of its own: a **request's reply subject is
not checked against the requester's permissions** either. The server checks a
publish against the subject published to, and answers a permitted JetStream
API request — a pull's deliveries, a consumer's info, an ack's confirmation —
on whatever reply subject the request named (only `$JS.ACK.` and `_GR_.`
replies are refused). As a GATEWAY user, the scheduler's pull grant on
`budget-writeback` was enough to send `MSG.NEXT` with reply
`gateway.budget.delta` and have the server copy deltas back into
`GATEWAY_BUDGET_DELTAS` (double-counted spend once past the 12m dedup window;
with discard-old, a flood evicts real deltas), or steer answers into the
cooldown KV. In `SCHEDULER` the same reply subject is SCHEDULER's, where no
stream exists. `TestSecuredSchedulerCannotStoreIntoGatewayByReplySubject`
(elitea-scheduler) makes every such request as the scheduler and asserts
that no GATEWAY stream gains a message; against the previous single-account
table the same test sees `GATEWAY_BUDGET_DELTAS` go from 4 to 11 messages.

The worker has an account of its own for the same reason (#1081 review). As a
RUNTIME user, its pull and info grants let it name a command subject
(`elitea.rt.v1.<route>.d.<token>`) as the reply: `MSG.NEXT` copied a signed
command into another route's stream, and info answers filled
`ELITEA_RT_V1_AGENT` to its `MaxMsgs` — the producer was then refused
"maximum messages exceeded", and with no delete or purge grant the junk
stayed until `MaxAge` (up to 26h). In `WORKER` every such reply lands in
WORKER, whose JetStream holds the dead-letter bucket alone (which the worker
writes anyway). The bucket is WORKER's and not RUNTIME's so that the producer,
which stays in RUNTIME as the streams' writer, cannot steer one of its own
answers into `$KV.ELITEA_RT_V1_DEADLETTER.<key>` and forge a dead letter.
`TestSecuredWorkerCannotStoreIntoCommandStreamsByReplySubject`
(elitea-main, `internal/transport/commandbus`) makes every request the worker
may make with replies on every route's command subject and on WORKER's own
JetStream API, and the producer's requests with replies on the bucket, and
asserts that no stream changes; against the previous table the same attack
took `ELITEA_RT_V1_VALIDATE` from 0 to 4 messages.

**The cross-account flows**, and nothing else crosses:

* `GATEWAY` exports the stream `gateway.events.project.*.events` (the
  per-project `budget.soft_alert`) to `MAIN` only, and `MAIN` imports it, so
  the project SSE relay can forward it. `gateway.events.ops.>` (the
  operator-only loss record) is not exported.
* `GATEWAY` exports to `SCHEDULER` only, as **services**, exactly what a bound
  pull consumer uses on exactly one durable:
  `$JS.API.CONSUMER.INFO.GATEWAY_BUDGET_DELTAS.budget-writeback`,
  `$JS.API.CONSUMER.MSG.NEXT.GATEWAY_BUDGET_DELTAS.budget-writeback`
  (`response_type: stream` — one pull, a batch of deliveries) and
  `$JS.ACK.GATEWAY_BUDGET_DELTAS.budget-writeback.>`. `SCHEDULER` imports the
  two API subjects under the JetStream API prefix `JS.GATEWAY.API`
  (`natsconn.SchedulerGatewayJSAPIPrefix`; the scheduler opens JetStream with
  `jetstream.NewWithAPIPrefix`), because an account without JetStream answers
  every `$JS.API` request itself with "JetStream not enabled". The ack
  subjects keep their name: they are each delivery's reply subject. A
  service's answer goes back to the requester's reply subject in the
  requester's account.
* `GATEWAY` exports to `MAIN` only, as **services**, the same three subjects
  on exactly one durable, `security-signal-ingest` on
  `GATEWAY_SECURITY_SIGNALS` (ADR-0058 section 4, #2343):
  `$JS.API.CONSUMER.INFO.GATEWAY_SECURITY_SIGNALS.security-signal-ingest`,
  `$JS.API.CONSUMER.MSG.NEXT.GATEWAY_SECURITY_SIGNALS.security-signal-ingest`
  (`response_type: stream`) and
  `$JS.ACK.GATEWAY_SECURITY_SIGNALS.security-signal-ingest.>`. `MAIN` has its
  own JetStream, so its own `$JS.API` reaches its own buckets; it imports the
  two API subjects under the prefix `JS.GATEWAY.API`
  (`natsconn.MainGatewayJSAPIPrefix`; elitea-main opens a second JetStream
  context with `jetstream.NewWithAPIPrefix` to drain the signals). elitea-main
  is not a GATEWAY user for the scheduler's reason: a pull's answer lands on
  the reply subject it names, and across the import that subject is MAIN's.
  The gateway may publish on `gateway.security.signal.v1.*` and read the
  stream's info and may not touch any consumer (`$JS.API.CONSUMER.>` is
  denied); elitea-main may bind, pull and ack and may not publish on the
  subject (`gateway.>` is denied) or create a consumer; only the GATEWAY
  bootstrap creates the stream and the consumer.
  The volume stream (#2569) repeats this exactly: three more services,
  `$JS.API.CONSUMER.INFO|MSG.NEXT.GATEWAY_SECURITY_SIGNALS_VOLUME.security-signal-volume-ingest`
  and `$JS.ACK.GATEWAY_SECURITY_SIGNALS_VOLUME.security-signal-volume-ingest.>`,
  imported by MAIN under the same prefix; the gateway may publish on
  `gateway.security.volume.v1.*` and read the volume stream's info only;
  elitea-main may publish on neither signal subject.
  `TestSecuredSecuritySignalStreamOnTheChartsPermissions` (gateway) and
  `TestSecuredMainDrainsTheGatewaySignalStreamOnly` (elitea-main,
  `internal/securitysignal`) prove both halves on the rendered config.
* `RUNTIME` exports to `WORKER` only, as **services**, the same three subjects
  for each of the three worker durables (`elitea-configuration-worker-v1` on
  `ELITEA_RT_V1_VALIDATE`, `elitea-agent-worker-v1`, `elitea-index-worker-v1`):
  `CONSUMER.INFO`, `CONSUMER.MSG.NEXT` (`response_type: stream`) and
  `$JS.ACK.<stream>.<durable>.>`. `WORKER` imports the API subjects under the
  prefix `JS.RUNTIME.API` (`natsconn.WorkerRuntimeJSAPIPrefix`; the Rust and
  Python workers open their command-bus JetStream context with it when they
  present an identity, and use WORKER's own `$JS.API` for the dead-letter
  bucket). No `STREAM.INFO` is exported: the workers verify their durable,
  elitea-main verifies the streams.
* `MAIN` exports the stream `elitea.credentials.v1.changed`
  (`natsconn.CredentialChangeSubject`, issue #3515) to `GATEWAY` only, and
  `GATEWAY` imports it unmapped. elitea-main publishes one event after it
  commits a change of an `ai_credentials` row or of a project vault; the
  gateway drops the credential cache entries the event names. The payload is
  JSON of at most 256 bytes, `{"v":1,"owner_project_id":"<project GUID>"}` with an optional
  `"configuration_id"`; it never carries a secret value or a secret name.
  Core NATS, at most once: a lost event costs at most one
  `GATEWAY_CREDENTIAL_CACHE_TTL`, and the gateway drops its whole cache when
  its connection comes back. Only `elitea-main` may publish the subject and
  only `elitea-llm-gateway` may subscribe to it; elitea-main does not read it.

**One subject family per producer.** The project SSE route
(`GET /api/v2/events/prompt_lib/{projectID}`) reads five subjects and accepts
only its own event types from each:

| Family | Subject | Account | Publisher | Accepted type |
|---|---|---|---|---|
| presence | `elitea.events.project.<id>.presence` | MAIN | elitea-main only | `canvas.editors` |
| workspace | `elitea.events.project.<id>.workspace` | MAIN | elitea-main only | `workspace.handoff` (relayed only to each frame's audience) |
| conversations | `elitea.events.project.<id>.conversations` | MAIN | elitea-main only | `conversation_activity`, and the per-interrupt HITL frames `agent_hitl_resolved`, `agent_fanout_wake_admitted` (relayed only to each frame's audience, to a caller who may list conversations) |
| provider tokens | `elitea.events.project.<id>.provider_tokens` | MAIN | elitea-main only (the replica that holds the invocation's token stream, issue #3975) | `provider_token`, `provider_token_end` (relayed only to each frame's audience: the user who invoked the provider tool) |
| gateway | `gateway.events.project.<id>.events` | GATEWAY, imported into MAIN | elitea-llm-gateway only | `budget.soft_alert` |

The security signal stream route (`GET /api/v2/console/security_signals/stream`,
ADR-0058 E5.12) reads one more subject, `elitea.events.security.signals` in
MAIN: elitea-main publishes there each signal after it commits (ids and enums
only), and each replica subscribes once and relays a frame only to a viewer who
may see its project. Only `elitea-main` publishes or reads it.

So the gateway cannot forge a `canvas.editors` roster into a project's stream
(its subject is the gateway's, and the route drops that type there), and
elitea-main cannot publish on the gateway's family at all.

Every user may subscribe to its own inbox prefix `_INBOX_<identity>.>` only
(each client sets `nats.CustomInboxPrefix`), so nobody reads another client's
JetStream API replies or acks. Nobody may delete or purge a stream; only each
account's bootstrap identity may create or update one, or create a consumer —
a consumer-create grant is also the right to aim a push consumer's deliveries
anywhere in the account. The one exception is elitea-main's presence watcher
(an ordered consumer on its own bucket, inside MAIN). So the scheduler binds
to the `budget-writeback` pull consumer the GATEWAY bootstrap creates (with
the AckWait, MaxDeliver and MaxAckPending in `deploy/helm/elitea natsBootstrap`
`deltas.writeback`)
and cannot redefine it (SCHEDULER is not even exported a consumer-create
subject), and the gateway holds no consumer grant at all.

### The permission table

| Account | Identity | May publish | May subscribe |
|---|---|---|---|
| MAIN | `elitea-main` | `elitea.events.project.*.presence` (its presence family); `elitea.events.project.*.workspace` (its workspace handoff family); `elitea.events.project.*.conversations` (its conversation activity family); `elitea.events.project.*.provider_tokens` (its provider token family, #3975); `elitea.events.security.signals` (the security signal live feed); `$KV.ELITEA_CANVAS_PRESENCE.>`; `$JS.API.STREAM.INFO.KV_ELITEA_CANVAS_PRESENCE`; `$JS.API.CONSUMER.{CREATE.KV_ELITEA_CANVAS_PRESENCE.>,DELETE.KV_ELITEA_CANVAS_PRESENCE.*}` (the presence watcher); `$JS.FC.KV_ELITEA_CANVAS_PRESENCE.>`; `$KV.ELITEA_PLATFORM_MCP_REPLAY.>`, `$JS.API.STREAM.INFO.KV_ELITEA_PLATFORM_MCP_REPLAY`, `$JS.API.DIRECT.GET.KV_ELITEA_PLATFORM_MCP_REPLAY.>` (the platform MCP replay: claim, answer, release, read back; no consumer); `elitea.credentials.v1.changed` (credential change events, exported to GATEWAY; publish only). Denied: `gateway.>` (it never speaks for the gateway), stream admin | `elitea.events.project.*.presence`, `elitea.events.project.*.workspace`, `elitea.events.project.*.conversations`, `elitea.events.project.*.provider_tokens`, `gateway.events.project.*.events` (imported), `elitea.events.security.signals`, `_INBOX_elitea-main.>` |
| MAIN | `elitea-nats-bootstrap-main` | `$JS.API.INFO`, `STREAM.{NAMES,LIST}`, `STREAM.{INFO,CREATE,UPDATE}.KV_{ELITEA_CANVAS_PRESENCE,ELITEA_PLATFORM_MCP_REPLAY}` | `_INBOX_elitea-nats-bootstrap-main.>` |
| GATEWAY | `elitea-llm-gateway` | `gateway.budget.counter.>`, `gateway.ratelimit.counter.>`, `gateway.budget.delta`, `gateway.events.project.*.events`, `gateway.events.ops.>`, `$KV.GATEWAY_ALERT_COOLDOWN.>`; `STREAM.INFO` on its four assets; `DIRECT.GET` on `GATEWAY_BUDGET`, `GATEWAY_RATELIMIT`, `KV_GATEWAY_ALERT_COOLDOWN`. Denied: stream admin, every `$JS.API.CONSUMER.>`. Nothing in `elitea.>` | `_INBOX_elitea-llm-gateway.>`, `elitea.credentials.v1.changed` (imported from MAIN) |
| GATEWAY | `elitea-nats-bootstrap-gateway` | `$JS.API.INFO`, `STREAM.{NAMES,LIST}`, `STREAM.{INFO,CREATE,UPDATE}` on its four assets, `CONSUMER.{CREATE,INFO}` on `GATEWAY_BUDGET_DELTAS.budget-writeback` | `_INBOX_elitea-nats-bootstrap-gateway.>` |
| SCHEDULER | `elitea-scheduler` | `JS.GATEWAY.API.CONSUMER.{INFO,MSG.NEXT}.GATEWAY_BUDGET_DELTAS.budget-writeback`, `$JS.ACK.GATEWAY_BUDGET_DELTAS.budget-writeback.>` — the three imported services, nothing else; it binds to the consumer the GATEWAY bootstrap creates | `_INBOX_elitea-scheduler.>` |
| RUNTIME | `elitea-main-runtime` | `elitea.rt.v1.{validate,agent,index}.d.*` (commands), `elitea.rt.v1.replay.wake`, `elitea.rt.v1.security.invalidation`, `elitea.rt.v1.safety.suspension`; `STREAM.INFO` and `DIRECT.GET` on `ELITEA_RT_V1_{VALIDATE,AGENT,INDEX}`; `CONSUMER.INFO` on their durables. Denied: `$JS.ACK.>`, `MSG.NEXT`, `$KV.>`, stream admin, consumer create/delete | `_INBOX_elitea-main-runtime.>`, `elitea.rt.v1.replay.wake`, `elitea.rt.v1.security.invalidation`, `elitea.rt.v1.safety.suspension` |
| RUNTIME | `elitea-nats-bootstrap-runtime` | `$JS.API.INFO`, `STREAM.{NAMES,LIST}`, `STREAM.{INFO,CREATE,UPDATE}` on the three route streams, `CONSUMER.{CREATE,INFO}` on the three route durables | `_INBOX_elitea-nats-bootstrap-runtime.>` |
| WORKER | `elitea-worker` | `JS.RUNTIME.API.CONSUMER.{INFO,MSG.NEXT}` and `$JS.ACK` on its three durables only — the nine imported services, nothing else in RUNTIME; `$KV.ELITEA_RT_V1_DEADLETTER.>` + its `STREAM.INFO` (dead letters, WORKER's own JetStream). Denied: `elitea.rt.v1.>`, stream admin, consumer create/delete | `_INBOX_elitea-worker.>` |
| WORKER | `elitea-nats-bootstrap-worker` | `$JS.API.INFO`, `STREAM.{NAMES,LIST}`, `STREAM.{INFO,CREATE,UPDATE}` on `KV_ELITEA_RT_V1_DEADLETTER` | `_INBOX_elitea-nats-bootstrap-worker.>` |
| SUBAPP | `elitea-deepwiki` | `elitea.subapp.deepwiki.cancel.*` — its own application's cancels, nothing else | `elitea.subapp.deepwiki.cancel.*`, `_INBOX_elitea-deepwiki.>` |
| SUBAPP | `elitea-inventory` | `elitea.subapp.inventory.cancel.*` | `elitea.subapp.inventory.cancel.*`, `_INBOX_elitea-inventory.>` |

The RUNTIME and WORKER rows are the runtime command bus (`../../../docs/runtime-command-bus.md`):
elitea-main presents `elitea-main-runtime` with `ELITEA_RUNTIME_NATS_URL` and
`ELITEA_RUNTIME_NATS_TLS_{CA,CERT,KEY}_FILE`, separate from its live-update
identity; the Rust and Python workers present `elitea-worker`
(`runtime.json` `nats_*`). Neither the producer nor the worker may create a
consumer; the replay wake-up is published and subscribed by the producer only,
inside RUNTIME.

Every grant is exercised by a test that runs the service's REAL code against a
nats-server started from this chart's rendered `nats.conf`, after the real
`bootstrap.sh` (`libs/go/natsconn/natstest`; run by `ci-go.yml` and
`ci-gateway.yml`). That is how the table was trimmed: grants the code never
used are gone, and the two the first draft missed (the cooldown bucket's direct
get, and direct gets — not `MSG.GET` — on the counter streams) are in. The
exception is `$JS.FC.KV_ELITEA_CANVAS_PRESENCE.>`, which the server only asks
for when a watcher falls behind. To probe a grant locally:

```bash
scripts/nats/render-secure-conf.sh /tmp/nats-secure.conf
ELITEA_TEST_NATS_SERVER_BIN=$(command -v nats-server) \
ELITEA_TEST_NATS_SECURE_CONF=/tmp/nats-secure.conf \
ELITEA_TEST_NATS_CLI_BIN=$(command -v nats) \
  go test -run Secured ./services/elitea-main/cmd/elitea-main/
```

`templates/guards.yaml` refuses a render that turns TLS, `verify_and_map`, the
NetworkPolicy or route TLS off, points route TLS at the client certificate or
the client CA, or turns route verification off; sets `no_auth_user`, `allow_non_tls` or a
top-level `authorization` block; declares accounts other than exactly `MAIN`,
`GATEWAY`, `SCHEDULER`, `RUNTIME`, `WORKER` and `SUBAPP`, MAIN/GATEWAY/RUNTIME
without JetStream, SCHEDULER or SUBAPP with it, SUBAPP with anyone but the two
hosts or with any subject beyond the host's own application's cancels, or WORKER's without `max_streams: 1`; puts
`elitea-scheduler` anywhere but SCHEDULER, `elitea-worker` anywhere but
WORKER, or anyone else in either; declares an identity twice, a non-URI, password, nkey or
token user, or a JetStream account without exactly its own bootstrap; lets a
user subscribe to `_INBOX.>`/`>`/`$JS.API…`; lets anyone delete or purge a
stream or anyone but the account's bootstrap create or update one; or widens
the exports/imports beyond GATEWAY's soft-alert stream to MAIN, the three
budget-writeback services to SCHEDULER, the three security-signal-ingest
services and the three security-signal-volume-ingest services to MAIN, RUNTIME's worker-durable services to WORKER and MAIN's credential change stream to GATEWAY (subject,
account, response type and the `JS.GATEWAY.API` / `JS.RUNTIME.API` mappings
are all pinned).

### Network

`templates/networkpolicy.yaml` admits 4222 only from pods labelled
`app.kubernetes.io/name` ∈ {`elitea-main`, `elitea-worker-python` (the worker
pods, Rust or Python image), `elitea-llm-gateway`, `elitea-scheduler`,
`nats-bootstrap`} (`nats.networkPolicy.clients`, per-entry namespace), 6222 only
between the NATS pods (HA), 7777 (exporter) from `nats.networkPolicy.metricsFrom`,
and 8222 (monitoring, `/jsz`) from `nats.networkPolicy.monitoringFrom` — the KEDA
operator, whose `nats-jetstream` scaler sizes the worker fleet on consumer lag.
The exporter sidecar reads 8222 over localhost and kubelet probes are not
subject to NetworkPolicy.

The bootstrap Job's `issue` init container calls the Kubernetes API server
(`kubernetes.default.svc`), so under an egress NetworkPolicy that does not
admit it (default-deny, or "no private ranges") the pod labelled
`app.kubernetes.io/name: nats-bootstrap` + `app.kubernetes.io/instance:
<release>` needs egress to the API server's endpoints (TCP 6443 or 443) as
well as DNS and 4222; without it every call fails with `curl: (7)` and
`answered HTTP 000`. `natsBootstrap.networkPolicy` (opt-in,
`templates/natsBootstrap/networkpolicy.yaml`) renders that allowance from the
endpoint addresses you list
(`docs/upgrading/2026-11-22-2911-nats-bootstrap-job-needs-api-egress.md`).

## Assets (all owned by `nats-bootstrap`)

| Asset | Account | Kind | Purpose |
|-------|---------|------|---------|
| `GATEWAY_BUDGET` | GATEWAY | stream (AllowMsgCounter, allow_direct, 1 msg/subject, 12m dedup) | int64 nano-USD budget counters (`Nats-Incr`) |
| `GATEWAY_RATELIMIT` | GATEWAY | stream (AllowMsgCounter, allow_direct, MaxAge 5m) | per-minute rate-limit counters |
| `GATEWAY_BUDGET_DELTAS` | GATEWAY | stream (72h / 1 GiB / 5M, 12m dedup) | write-behind deltas, drained by `budget-writeback` |
| `GATEWAY_ALERT_COOLDOWN` | GATEWAY | KV (TTL 4h) | 80% soft-alert cooldown (`kv.Create` = SETNX-with-TTL) |
| `ELITEA_CANVAS_PRESENCE` | MAIN | KV (TTL 2m, history 1) | canvas presence rosters |
| `ELITEA_PLATFORM_MCP_REPLAY` | MAIN | KV (TTL 15m, history 1, 256 KiB values, 512 MiB) | platform MCP call claims and answers: a retried `executePlatformMcpTool` call (a platform server has no toolkit id) with the same Idempotency-Key replays on any replica instead of running again |
| `GATEWAY_SECURITY_SIGNALS` | GATEWAY | stream (subjects `gateway.security.signal.v1.*`, file, **discard new**, MaxAge = the reconcile window min(7d, `natsBootstrap.securitySignals.retentionDays`), 1 GiB, 12m dedup) | the gateway's security signals (ADR-0058 section 4), drained by `security-signal-ingest`; a full stream refuses the publish and never evicts an old signal |
| `GATEWAY_SECURITY_SIGNALS` / `security-signal-ingest` | GATEWAY | durable pull consumer (explicit ack, AckWait 30s, MaxDeliver -1, MaxAckPending 1000) | elitea-main's signal drain, through service imports from MAIN; it binds only |
| `GATEWAY_SECURITY_SIGNALS_VOLUME` | GATEWAY | stream (subjects `gateway.security.volume.v1.*`, file, **discard new**, MaxAge `natsBootstrap.securitySignalsVolume.maxAge` (24h; whole hours, 1h or more, the chart refuses a value above the content stream's MaxAge), 256 MiB, 12m dedup) | the gateway's high-volume security signals (`resource.*`, `access.authn_*`; #2569), its own byte limit so a flood never refuses a content signal |
| `GATEWAY_SECURITY_SIGNALS_VOLUME` / `security-signal-volume-ingest` | GATEWAY | durable pull consumer (explicit ack, AckWait 30s, MaxDeliver -1, MaxAckPending 1000) | elitea-main's second drain, through service imports from MAIN; it binds only |
| `GATEWAY_BUDGET_DELTAS` / `budget-writeback` | GATEWAY | durable pull consumer (explicit ack, AckWait 30s, MaxDeliver -1 and MaxAckPending 40000; the scheduler defers with a 5s-to-60s backoff, and a delayed redelivery keeps its pending slot for the delay) | the scheduler's write-back drain; it binds only |
| `ELITEA_RT_V1_{VALIDATE,AGENT,INDEX}` | RUNTIME | WorkQueue streams (discard new + per subject, 1 msg/subject, ≤1,000,000 msgs (default 1024), `maxBytes` (default 64 MiB), 64 KiB msgs, MaxAge 3h/26h/26h, 2m dedup, allow_direct, deny delete/purge) | the runtime command bus, one stream per route |
| `elitea-{configuration,agent,index}-worker-v1` | RUNTIME | durable pull consumers (AckWait 60s, MaxDeliver -1, MaxWaiting 512) | the workers' shared consumer, one per stream; they bind only |
| `ELITEA_RT_V1_DEADLETTER` | WORKER | KV (TTL 7d, history 1) | poison commands the workers recorded |

Every JetStream write is synced before it is acknowledged:
`jetstream { sync_interval: always }` (`values.yaml`, owner decision for the
command bus; it applies to every account's streams on the server).

The services **bind** and verify what their code depends on (counter flag,
direct get, dedup windows, TTLs); they create nothing, and a missing asset is a
boot error naming the bootstrap Job. The one exception is
`ELITEA_PLATFORM_MCP_REPLAY`: only platform MCP tools of desktop local turns
need it, so when it is missing or misconfigured elitea-main logs an error
naming the Job and starts without it (those calls then answer 501 and never
run); restart elitea-main after the Job has run. Re-running the bootstrap
reconciles drift (`stream edit` / `kv edit`).

**`max_file_store` must hold the reservations**: `GATEWAY_BUDGET_DELTAS`
and `GATEWAY_SECURITY_SIGNALS` reserve their `MaxBytes` (1 GiB each), and
`GATEWAY_SECURITY_SIGNALS_VOLUME` 256 MiB, about 2.25 GiB together, up front, so a smaller JetStream file store refuses the streams
("insufficient storage resources"). The default PVC is 10Gi.

### The security-signal stream's reconcile window (ADR-0058 section 4, #2343)

elitea-main backfills a gateway signal from the verdict and request-log rows
(the reconcile routine, #2350) for as long as a message can wait in
`GATEWAY_SECURITY_SIGNALS`, so the stream's `max_age` must not outlive those
rows. The bootstrap Job has no database access and cannot read the retention
classes, so the operator states the shortest of the `gateway_request_log`
and guardrail verdict retention in `natsBootstrap.securitySignals.retentionDays`
(empty = not shorter than 7 days). The chart helper
`elitea.securitySignalStreamMaxAge` computes `min(7d, retentionDays)` once and
feeds it to the bootstrap (`NATS_SIGNALS_MAX_AGE`) and to elitea-main
(`ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE`), so the stream and the reconcile
window are one value. The bootstrap prints the effective window on every
run. Keep the value equal to the retention policy: elitea-main refuses a
retention write below the stream's `max_age` (#2649). This differs from the
ADR's text, which has the bootstrap read the classes; it is recorded as an
ADR gap.

The volume stream has its own `max_age` (`natsBootstrap.securitySignalsVolume.maxAge`)
but elitea-main is told only the content stream's: its volume drain checks
the signed event time against `ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE` too.
The helper `elitea.securitySignalVolumeStreamMaxAge` therefore refuses a
volume `maxAge` above the content stream's clamped `max_age`, so no volume
message can outlive the age elitea-main accepts.

### Signed security-signal messages (ADR-0058 section 4, #2344)

The NATS permissions above decide who may publish on
`gateway.security.signal.v1.*`. They do not prove that a message came from the
gateway: a workload that holds a stolen `elitea-llm-gateway` credential can
publish there too. So the gateway signs every signal message with its Ed25519
signing key (`internal/signalpub`; key file
`ELITEA_SECURITY_SIGNALS_GATEWAY_SIGNING_KEY_FILE`). elitea-main verifies the
exact received bytes before it decodes anything
(`internal/securitysignal/signature.go`; public keys
`ELITEA_SECURITY_SIGNALS_GATEWAY_PUBLIC_KEYS_FILE`, one or two during a
rotation, and the key id picks the key).

- Signed bytes: `key_id 0x0a subject 0x0a event_id 0x0a body`, where the event
  id is the `Nats-Msg-Id` header (the JetStream dedup id) and the body is the
  message data exactly as published. Headers: `Elitea-Signature-Key-Id` and
  `Elitea-Signature` (`ed25519:` and the padded base64 of the signature).
  `services/elitea-main/internal/securitysignal/testdata/signed-frames.json`
  pins the framing in both Go modules.
- Refused before decode, counted in
  `elitea_security_signal_signature_refused_total{reason}`: `unsigned`,
  `malformed`, `unknown_key`, `bad_signature`, `key_missing` (elitea-main
  holds no gateway public key). A refused message is never ingested. The
  drain (#2349, below) terminates it so it cannot block the stream; with no
  gateway public key at all it pauses instead.
- The gateway counts its sign results in
  `gateway_security_signal_sign_total{result}` (`signed`, `key_missing`,
  `bad_message`). With no signing key it signs nothing, and the publisher
  (#2345) publishes nothing that elitea-main would refuse.
- Not covered: a writer of the database. Reconcile (#2350) builds signals from
  `gateway.guardrail_verdicts` and `gateway.llm_request_logs` rows, and the
  default chart gives elitea-main, the scheduler and the gateway one DSN.
- An exact redelivery verifies again and is a duplicate at ingest (the ledger
  is unique on the event id).

### The gateway's publisher and Main's drain (ADR-0058 section 4, #2345, #2349)

**Publisher (gateway, `internal/signalpub`).** One message per signal on
`gateway.security.signal.v1.<category>_<name>`, or for `resource.*` and
`access.authn_*` on `gateway.security.volume.v1.<category>_<name>` (one route
table, `natsconn.SecuritySignalSubjectFor`, shared with elitea-main's
decoder; `content.*` never goes to the volume stream) (the type with its dot as an
underscore, so it is one token under the stream's `*` filter), body the
version 1 JSON wire type, `Nats-Msg-Id` = the event id, signed as above.
`Publish` never blocks: a buffer of 4096 signals, two workers, one publish
each with a 2 s bound and no retry. A full buffer drops the new signal
(`gateway_security_signal_dropped_total`); a refused or failed publish, or
no signing key, moves `gateway_security_signal_publish_failed_total{type,stream}`. Without
`GATEWAY_NATS_URL` there is no publisher. The gateway does not bind the
stream at start: a missing stream fails a publish (counted), never the start.

**Drain (elitea-main, `internal/securitysignal`, drain.go).** Main drains
the stream through its service imports: it opens a JetStream context with
`natsconn.MainGatewayJSAPIPrefix` on the live-update connection
(`ELITEA_EVENTS_NATS_URL`; the default prefix in compose's one-account
posture), binds `security-signal-ingest` (it must be a pull consumer
filtered to exactly `gateway.security.signal.v1.*` with explicit acks), and
never creates or changes a consumer. A supervisor binds again with backoff
(1 s to 30 s) when the consumer is missing or lost; the backoff resets only
after a drain fetched successfully, so a bind that works with a pull that
does not never loops tightly. Each fetch takes up to 100 waiting
messages, or waits up to 5 s for the next one; each message is verified,
decoded, checked against the signed event time
(older than `ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE` plus 5 minutes, or more
than 5 minutes ahead: terminated as `expired` / `future`; unset or not a
duration means 7 days), and ingested in one transaction; `InProgress`
resets each message's 30 s AckWait just before the transaction (bounded at
20 s), and a message is acked only after the commit. Terminated with a
counted reason: a refused signature, an undecodable body, the age window,
a permanent ingest refusal (`rejected:<reason>`), and a row the database
refuses for its data (SQLSTATE class 22 or 23: the batch is then ingested
one signal at a time, and only that one is terminated as
`storage_refused`). Nak'd with 5 s doubling
to 60 s (MaxDeliver -1, so only `max_age` bounds it): a database or ingest
failure. Paused (no fetch, re-checked every 30 s, one log line per change):
no gateway public key, no deployment HMAC key, or severity overrides never
read. Counter: `elitea_security_signal_drain_total{result,reason}`. Every
replica drains; ingest is idempotent on the event id, so there is no
advisory lock and no in-memory dedup. The drain holds one database
connection at a time and is joined at shutdown before the pool and the
NATS connection close.

Main runs this drain twice, once per stream (#2569): `security-signal-ingest`
filtered to `gateway.security.signal.v1.*` and `security-signal-volume-ingest`
filtered to `gateway.security.volume.v1.*`, each with its own supervisor,
loop, database connection, counters and lag source (`gateway_stream`,
`gateway_volume_stream`). The decoder accepts the volume subject only for the
volume types, and the signal subject for every type (a gateway older than
the volume stream, during a rolling upgrade).

**Reconcile (elitea-main, reconcile.go, #2350).** Once a minute one replica
(an advisory lock per page) reads the non-pass verdict rows and the
gateway-refused request-log rows (`error_code` `rate_limit_error` or
`budget_exceeded`) of the window (the content stream's `max_age`) that are
older than 2 minutes and have no ledger row with their event id, and ingests
each as the gateway would have published it, with attribution `reconciled`.
It skips a row a coalescing window already stands for (its event id
folded, or its time spanned by a window of its type and project), and it
runs only alongside the drains.

## Raising MaxWaiting

`natsBootstrap.runtime.<route>.maxWaiting` (default 512, 1 to 100,000) is the
number of pull requests the broker holds for a route's consumer at one time.
The broker fixes it when the consumer is created, and the bootstrap Job only
edits the settings JetStream lets an existing consumer change, so a new value
does not reach a consumer that already exists. The Job logs a `WARN` line
naming the route and both values when they differ. A default install never
needs this section. To raise it:

1. Set the new value in `natsBootstrap.runtime.<route>.maxWaiting`.
2. Scale the route's workers to zero (their pulls end, and nothing is lost:
   the commands stay in the stream and in the outbox).
3. Delete the route's two consumers with `nats consumer rm` (the plain and the
   governed one) as the bootstrap identity.
4. Run the bootstrap Job again (a `helm upgrade` does). It creates the
   consumers with the new value.
5. Scale the workers back up. Unacknowledged commands are delivered again;
   the worker's claim makes a second delivery harmless.

## NATS Server version

**NATS Server 2.12.0+ is required** for `Nats-Incr` (ADR-49). Both profiles
pin `nats:2.12.0`, the scratch image (no OS; it was `2.12.0-alpine` until
2026-10, and NATS publishes no Debian variant). The upstream chart runs no
shell in the server container: its probes are `httpGet` on the monitoring
port, and its preStop hook execs `nats-server`, which is on the image's `PATH`.
Compose, CI and the test scripts run the same tag (render-nats-security.sh
asserts it); compose probes readiness from the `nats-health` sidecar. The
bootstrap needs natscli 0.3.0+ (`--allow-counter`;
nats-box 0.20.2 ships 0.5.1).

## Profiles (design §8.1.1)

`values.yaml` (`nats`: security, permission table, scale-1 topology) is always
applied; the HA file layers the topology on top. `Chart.yaml` and `Chart.lock`
pin the upstream chart as a dependency. The published OCI chart carries it;
from a clone, `deploy/helm/elitea/build-deps.sh` (`helm dependency build`)
fetches it into `charts/`, which is never committed. To bump it: change the
version in `Chart.yaml`, `helm dependency update deploy/helm/elitea`, commit
`Chart.lock`.

### scale-1 — the default

Single NATS node, assets at `replicas = 1`, file storage. HA is intentionally
waived. Nothing to set (the chart derives the gateway's
`LLM_BUDGET_EXPECTED_REPLICAS` from its replica ceiling).

### HA (`values-nats-ha.yaml`) — opt-in

3 nodes, assets at `replicas = 3` (the file sets `natsBootstrap.replicas` too),
routes over TLS with mutual verification against the route CA (their own
identity, not a client's). The gateway's `LLM_BUDGET_EXPECTED_REPLICAS` is
derived by the chart from the gateway's replica ceiling (`autoscaling.maxReplicas`,
else `replicaCount`); an explicit value below it is refused.

```bash
helm upgrade --install elitea deploy/helm/elitea -n elitea \
  -f your-values.yaml -f deploy/helm/elitea/values-nats-ha.yaml
```

### Ordering

The bootstrap needs the server, and the server is a resource of the same
release, so the bootstrap runs after it (values.yaml, `natsBootstrap`, explains
the mechanics): a `post-install`/`post-upgrade` hook under Helm, a `Sync` hook in
the NATS sync wave (-10, with the server and its certificates) under Argo CD.
Under Argo CD the workloads (wave 0) start after the assets exist; under Helm
they restart until the hook has run. Do not pass `--wait` to the FIRST
`helm install`: it holds the post-install hook until every pod is Ready.

## Verifying

The server refuses a connection without a mapped certificate, so operator
commands present one, and an identity sees only its own account. The GATEWAY
bootstrap identity reads the gateway's streams. Its certificate lives one hour
after an install or sync, so run one first (`helm upgrade`, or
`argocd app sync elitea`) and read within the hour:

```bash
kubectl -n elitea get secret elitea-nats-bootstrap-gateway-nats-client-tls -o json \
  | jq -r '.data | to_entries[] | "\(.key) \(.value)"' \
  | while read -r k v; do echo "$v" | base64 -d > "/tmp/nats-$k"; done
kubectl -n elitea port-forward svc/elitea-nats 4222:4222 &
N="nats --server tls://elitea-nats:4222 --tlsca /tmp/nats-ca.crt --tlscert /tmp/nats-tls.crt --tlskey /tmp/nats-tls.key --inbox-prefix _INBOX_elitea-nats-bootstrap-gateway"
# (map elitea-nats to 127.0.0.1 in /etc/hosts for the server name to verify)
$N stream ls          # GATEWAY_BUDGET, GATEWAY_RATELIMIT, GATEWAY_BUDGET_DELTAS, KV_GATEWAY_ALERT_COOLDOWN
```

(`elitea-nats-bootstrap-main-nats-client-tls` the same way shows MAIN's
`KV_ELITEA_CANVAS_PRESENCE` and `KV_ELITEA_PLATFORM_MCP_REPLAY`, and nothing of GATEWAY's.)

Who is connected, as whom. The server image is `scratch` (no shell, no
`wget`), and 8222 is reachable in the cluster only from the KEDA operator,
so read it through a port-forward, which goes through the kubelet:

```bash
kubectl -n elitea port-forward pod/elitea-nats-0 18222:8222 &
curl -fsS 'http://127.0.0.1:18222/connz?auth=1' \
  | jq -r '.connections[] | "\(.name)\t\(.account)\t\(.authorized_user)"'
kill %1
```

Every connection must show one of the `spiffe://elitea.internal/nats/…` users,
in its plane's account. A plaintext `nats pub` or a pod outside the five client workloads must fail
(the first with a TLS/authorization error, the second with a connect timeout).
