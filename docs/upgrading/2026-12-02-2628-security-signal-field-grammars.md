# Security signal field grammars and author provenance (#2628, ADR-0058)

**What changes.**

- Ingest validates every string field of a security signal that a caller
  or an agent chooses (URL host, toolkit and MCP server names, labels,
  document, step, evidence and target ids, trace id, the account a sign-in
  attempt named) against the grammar of its field. A value that fails is
  dropped and the signal is stored without it; a dropped value is never
  logged.
- The account a sign-in attempt named is kept only when it matches exactly
  one existing account, and then only as that person's surrogate.
- For a signal about an attachment, a skill or another participant's
  message, ingest names the author from Elitea's own records
  (`signal.provenance.author`, `self_supplied`). Provenance that a client
  reported is marked `claimed: true` and names no author.
- A new metric, `elitea_security_signal_field_dropped_total`, counts the
  dropped values by `field` and `reason` (`grammar`, `too_many`,
  `no_match`, `lookup_failed`, `untrusted_origin`).
- Shared migration 0297 adds an index on `lower(email)` of
  `public.auth_core__user` (only where that table exists), so the
  case-insensitive account lookup is an index probe. The account table is
  small; the plain index build takes a short lock on it during the upgrade.
- No producer calls ingest yet, so no signal is recorded in this release.
  No configuration or Helm value.

**Who is affected.** Operators who scrape Elitea's metrics: one new counter
appears once producers are connected.

**What to do.** Nothing on upgrade. A sustained rise of
`elitea_security_signal_field_dropped_total` for one field points to a
producer that sends malformed values, or to someone sending crafted ones.
