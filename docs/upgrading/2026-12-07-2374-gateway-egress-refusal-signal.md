# LLM gateway: a provider host outside the egress allowlist raises a security signal (#2374, ADR-0058)

**What changes.**

- When the gateway refuses a provider credential at run time because its
  base URL is outside the egress allowlist, it now also raises an
  `egress.host_refused` (severity `medium`, disposition `blocked`), label
  `reason:host-not-allowed` and `credential_project:<id>`, with the project
  of the request and, for an agent run, its run id.
- The refused host and port are in the signal only, as
  `signal.provenance.url_host` with the new provenance kind `egress` (also
  added to the audit event schema's `provenance.kind` enum). The error
  returned to the caller and the gateway log line still omit the host.
- One signal per request project, credential and host per 60 seconds, with
  `signal.count`, published when the 60 seconds end: the signal can reach
  the ledger up to about a minute after the first refusal.
- No table backstop: a lost signal is counted on
  `gateway_security_signal_publish_failed_total` and reported as
  `platform.signal_dropped`.

**Who is affected.** Deployments with security signals on. SIEM consumers
that validate `provenance.kind` against a fixed list must accept `egress`.

**What to do.** Roll out elitea-main before or with the gateway: an older
elitea-main refuses an egress signal that carries a provenance or a count,
and counts it as not decodable. No setting, migration or chart value
changes.

**Rollback.** Roll back the gateway image; the signal stops. Rows already
stored stay in the ledger under its retention.
