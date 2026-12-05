# Credentials the authentication middleware refuses raise security signals (#2358, ADR-0058)

**What changes.**

- Each credential the authentication middleware refuses (a session, a
  token or API key, a device, a Form session, a run token, a principal)
  raises one `access.authn_failed` signal with the refusal reason of the
  log line (label `reason`) and the credential source (label `plane`). The
  signal never holds a cookie name, a cookie value or a token.
- A refused credential names nobody; an inactive principal behind a valid
  credential is named as the actor. These signals take the
  pre-authentication budget. A run token used outside its project or
  execution (`run_token_scope`) is an authenticated caller's refusal: it
  names the run's account and takes the budget for signed-in callers.
- A refusal that passes through two writers raises one signal. A refused
  sealed session cookie that falls through to a refused ordinary session
  cookie raises two signals with distinct event ids.
- When the pre-authentication aggregation table is full, its overflow
  entries now keep the first `reason` label, one entry per type and
  reason, so a flood of one reason never absorbs failed sign-ins.
- **A request with no credential at all raises no signal.** A signed-out
  request to a protected route (no cookie, token or API key) is routine
  signed-out traffic, not an authentication failure. Its 401 and its
  refusal log line (`no_credential`) are unchanged, and there is no
  `reason:no_credential` series to alert on.
- A store that did not answer (HTTP 503) and the step-up refusal
  `reauthentication_required` raise nothing. Every status, body and header
  is unchanged and no request waits for its signal.

**Who is affected.** SIEM and audit consumers of the signal export, and
installs that read the ledger: clients with an expired session now raise
`low` signals, folded per client key per second; signed-out clients raise
none. No migration, no Helm
key, no contract change.

**What to do.** Nothing. See *Credentials the authentication middleware
refuses* in the audit evidence and retention guide.
