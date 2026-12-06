# Security signals: the identity and access rules (#2367, ADR-0058)

**What changes.**

- Taxonomy 1.10.0 adds three detection rule types, each `high`:
  - `derived.authn_burst`: 10 failed sign-ins naming one account within 5
    minutes (the account is the target, never the actor), or
    `access.authn_throttled` for one client key, or its /24 (/48), in 3
    consecutive minutes.
  - `derived.authn_spray`: failed sign-ins for more distinct accounts within
    10 minutes than 3 times the deployment's 7-day baseline, and never fewer
    than 20.
  - `derived.authz_probe`: one principal within 10 minutes reaching 3
    distinct foreign entities, refused on 20 distinct routes, or refused 3
    role changes.
- A derived signal of a rule with several counts carries the label
  `half:<name>` naming the count that fired.
- The client-keyed count of `derived.authn_burst` is off while no trusted
  proxy CIDRs are configured; the rule evaluator then reports the posture
  entry `client_keyed_rules_off`.
- No migration: the history of the spray baseline is kept in the existing
  counter table and pruned with it after 7 days.

**Who is affected.** Installs that record security signals. A receiver that
validates `signal.taxonomy_version` should accept 1.10.0. In the first week
after the upgrade the spray baseline is short, so `derived.authn_spray`
fires at its floor of 20 accounts.

**What to do.** Set `ELITEA_TRUSTED_PROXY_CIDRS` (or the auth document's
`trusted_proxy_cidrs`) if Elitea runs behind a proxy and it is not set yet,
so the throttled count of `derived.authn_burst` can run. Every default and
tuning bound is on the docs page Audit evidence and retention, "Rules".
