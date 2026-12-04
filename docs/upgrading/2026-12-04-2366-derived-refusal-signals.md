# Existing refusals raise security signals; two optional signal fields (#2366, ADR-0058)

**What changes.**

- A governed credential deny (the `decision` audit event with action
  `credential.use`, or an `agent.session` audit event with effect `deny`)
  now also raises one `access.credential_denied` signal, in the same
  transaction as its audit event. The signal names the event (label
  `audit_event`), its decision id (label `decision`) and its reason codes
  (label `reason`, as many as the 16-label bound leaves: 14, or 15 without
  a decision id).
- A delegation the worker refused (the `delegation_refused` run event) now
  also raises one `access.delegation_refused` signal, in the transaction
  that accepts the run event, with the reason, the edge and the refusal code
  as labels and the calling agent as the actor.
- Each refusal of a remote agent assertion at the MCP endpoint (a refused
  assertion, an agent run that needs an agent credential, a call outside the
  asserted scope) now also raises one `access.delegation_refused`, through
  the request-path buffer, with the refusal code and its audit event as
  labels, always on the pre-authentication budget. The HTTP answer does not
  change. A check that could not run (HTTP 503) raises no signal.
- The audit event envelope (`libs/jsonschema/audit/v1/event.schema.json`)
  gains two optional fields under `signal`: `api`, the operation that was
  refused, and `src_endpoint`, an object with `svc_name`, the Elitea service
  that asked (one of a fixed list). Both are additive: an event without them
  is unchanged, byte for byte, and its chain hash is the same. The OCSF form
  now exports an `access.credential_denied` of a `credential.use` decision
  whose principal is a person as API Activity (6003), activity `Refuse`,
  status `Failure`, instead of a Detection Finding. The other derived
  refusals stay Detection Findings for now (an agent or no person as the
  actor, or no `src_endpoint`).
- A failed or refused signal never fails the refusal: it is counted
  (`elitea_security_signals_dropped_total{reason="ingest_error"}` or
  `elitea_security_signal_ingest_total{result="rejected"}`) and dropped.

**Who is affected.** SIEM and audit consumers of the signal export: the two
types now arrive, and the OCSF class of a person's `credential.use` deny is
API Activity. A consumer
that validates events against the JSON schema accepts the new optional
fields with the schema shipped in this release. No migration, no Helm key,
no proto change. Signals are recorded only once the deployment key is in
place.

**What to do.** Nothing. A SIEM rule that matched these refusals in the raw
audit events can use the signals instead. A consumer with a copy of the
event schema should take the one shipped in this release.
