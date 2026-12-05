# Runtime control plane refusals raise access.authn_failed signals (#2361, ADR-0058)

**What changes.**

- The runtime listener (port 9446) now raises one `access.authn_failed`
  signal (`low`, disposition `rejected`) for each call it refuses because the
  caller is not who it claims to be:
  - a workload session that is not an active session of the caller's
    verified workload identity, on any control, output or workspace RPC
    (label `reason:workload_session_not_accepted`);
  - a claimed command whose signature does not verify
    (`reason:command_authentication`);
  - a compiled-snapshot request from a peer with no verified workspace
    identity (`reason:peer_unverified`).
- Each signal carries the labels `plane:` and `rpc:`, the gRPC service and
  method as `signal.api`, and a client key: the peer's verified certificate
  identity, or its address (IPv4, or the IPv6 /64). It never holds a session
  id, producer id, fence token, command or signature.
- The execution id a refused call names is kept as the correlation id when it
  has the form Elitea mints. It is an unverified claim: the signal always
  lands in the platform partition with attribution `unresolved`, and it never
  attaches another project's run.
- Every answer, status and timing is unchanged. A session registry that
  cannot be read (retryable `DEPENDENCY_UNAVAILABLE`) raises nothing. The
  signal goes to the request-path queue's pre-authentication budget; a full
  budget drops and counts it. The execution id is not in the dedup key, so a
  flood from one peer writes one ledger row per key and window.

**Who is affected.** SIEM and audit consumers of the signal export: Workers
whose sessions were revoked, or a peer presenting someone else's session,
now show up as `access.authn_failed` in the platform partition. No migration,
no Helm key, no contract change.

**What to do.** Nothing.
