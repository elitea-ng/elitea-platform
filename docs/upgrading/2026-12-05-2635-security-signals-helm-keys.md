# Security signal store: chart keys `main.securitySignals` (#2635, ADR-0058)

**What changes.**

- New values block `main.securitySignals`, typed and bounded in
  `values.schema.json` with the bounds elitea-main checks at start-up:
  `enabled`, `enabledCategories`, `coalescingWindowSeconds`,
  `contentLevelCeiling`, `defaultIdentityMode`, `addressTruncation.*`,
  `buffer.*`, `preAuthAggregation.*`, `rowCaps.*`, `windowSweeper.*` and
  `keys.*`. Each key renders one `ELITEA_SECURITY_SIGNALS_*` variable in the
  `elitea-main-config` ConfigMap, always; the two gateway key files render
  on the `elitea-llm-gateway` Deployment. The defaults are the values
  elitea-main used before, so an install that sets nothing behaves as
  before. The full table is in the deployment configuration page, section
  "Security signal store".
- elitea-main now refuses to start on a value outside the bounds (a bad
  number, an unknown mode, a category list without `platform`), naming the
  variable and the chart key. Before, these values were constants.
- The render refuses `main.env` or `llmGateway.env` entries of these
  variables, and an unknown key under `main.securitySignals`.
- `enabled` and `enabledCategories` are validated but not applied: nothing
  turns the store or a category off before ADR-0058 E0.15a (#2561). A
  console save of the Security Signals section still wins over the chart
  value of the same key.

**Who is affected.** Installs that set any `ELITEA_SECURITY_SIGNALS_*`
variable in `main.env` or `llmGateway.env` (the key file variables were
allowed there until now): the render fails until the value moves.

**What to do.** Move each such entry to its key, for example
`main.env.ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE` to
`main.securitySignals.keys.hmacKeyFile` and
`llmGateway.env.ELITEA_SECURITY_SIGNALS_GATEWAY_SIGNING_KEY_FILE` to
`main.securitySignals.keys.gatewaySigningKeyFile`. Durations are whole
units in the chart (`addressTruncation.ledgerDelayHours`,
`addressTruncation.sweepIntervalSeconds`, `windowSweeper.intervalSeconds`,
`windowSweeper.graceSeconds`). The chart still mounts no key Secret (that
is E0.14c, #2639); keep mounting them with your own overlay. Nothing else
needs doing.
