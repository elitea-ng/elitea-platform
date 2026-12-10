# Break-glass sealed sign-in: source-range and attempt-limit refusals raise signals (#3341, ADR-0058)

**What changed.**

- A sealed break-glass sign-in refused because the client is outside
  `main.breakGlass.sealedSourceCidrs` (or its address cannot be resolved
  through the trusted proxy list) now raises `access.authn_failed` with
  `plane:sealed` and the new reason `reason:source_not_allowed`.
- A sealed sign-in refused by the per-client attempt limit now raises
  `access.authn_throttled` with `plane:sealed` and `stage:sealed_credential`.
- Both go to the pre-authentication budget: a flood from one client folds
  into one queue entry per second and the ledger's row caps apply. They
  carry the client key and nothing the caller typed. These two refusals
  still write no audit event, and the page, its status and its timing are
  unchanged. The refusals the limiter admitted keep raising
  `access.break_glass_refused`.

**Who is affected.** A SIEM rule that matches `access.authn_failed` by
`plane:` sees the new value `sealed`; one on `access.authn_throttled` by
`stage:` sees `sealed_credential`.

**What to do.** Nothing.
