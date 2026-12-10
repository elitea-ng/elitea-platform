# Detection rules egress_probe, guardrail_fail_open and secret_exposure (#2674, ADR-0058)

**What changes.**

- The signal taxonomy moves to 1.14.0 and adds three derived types, all of
  severity `high`: `derived.egress_probe`, `derived.guardrail_fail_open` and
  `derived.secret_exposure`.
- elitea-main's rule evaluator registers three rules that write them:
  - `egress_probe`: 10 distinct refused outbound hosts in one run within one
    hour.
  - `guardrail_fail_open`: one detector failing open (`error_open`) in 5
    distinct minutes within 5 minutes.
  - `secret_exposure`: a credential finding of at least `medium` confidence in
    the output stage of 3 distinct runs of one agent within one hour. A bare
    pattern match (`low`) does not count.
- `EliteaSecuritySignalHighSeverity` fires for the new types without a chart
  change, since it reads every `high` series.

**Rolling upgrade.** No migration. A previous-release replica does not
evaluate the new rules; the counters the new rules use are written by the new
replicas only, so a rule can fire a little later than its window during the
rollout. A SIEM that validates signal types against a pinned taxonomy needs
the 1.14.0 listing (`libs/jsonschema/audit/v1/signal-taxonomy.json`).

**Action.** None beyond the upgrade. To switch a rule off or change its count,
use the rule overrides as for the other rules.
