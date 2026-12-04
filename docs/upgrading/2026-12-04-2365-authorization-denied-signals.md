# Permission gate refusals raise access.authz_denied signals (#2365, ADR-0058)

**What changes.**

- Each refusal of a signed-in caller by the permission gate now also raises
  one `access.authz_denied` signal (`low`), whatever the HTTP status: the
  caller holds none of the required permissions, the permission resolver
  refuses the caller, or a desktop or mobile session reaches an
  administration-mode gate. The central administration gate's signals are in
  the platform partition; a project route's are in that project's partition.
- The signal names the route by its template in `signal.api` (kept only when
  it is one of the routes Elitea serves), the mode and the required
  permissions (registry names, at most 14) as labels, and the caller as the
  actor (a surrogate). It never names the caller's own permission set or
  roles, or an id from the URL.
- A configuration fault (no resolver, no valid project id) and an HTTP 500 for
  a resolver failure raise no signal.
- The signal is offered to the request-path buffer on the budget for
  signed-in callers. The refusal does not wait for it, and its status, body,
  headers and Audit Trail row are unchanged. A full buffer drops and counts
  the signal (`elitea_security_signals_dropped_total{reason="buffer_full_authed"}`).
- `signal.api` may now hold a route template (it starts with `/`, at most 128
  bytes) as well as an operation name. The OCSF form fills `api` for
  `access.authz_denied`; it stays a Detection Finding until `src_endpoint` is
  defined for a call from outside.

**Who is affected.** SIEM and audit consumers of the signal export: the new
signals reach the ledger and, with the export switch on, the SIEM. A page of
403 answers from one misconfigured client is folded by the 60-second
coalescing window. No migration, no Helm key, no contract change.

**What to do.** Nothing. Signals are recorded only once the deployment key is
in place.
