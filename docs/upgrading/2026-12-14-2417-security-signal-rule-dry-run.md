# Security signal rule dry run (#2417)

**What changes.** A new admin route,
`POST /api/v2/admin/security_signal_rules/{rule_id}:dry_run`
(`security.signals.manage`, refused under a break-glass elevation), replays a
draft of a rule over the stored signals of a range (7 days by default, at most
30) through the rule's own grouping and counting code, and answers how many
times it would have fired and the first ten fires. It writes nothing and
raises nothing. The rule editor on the Security signals **Rules** tab has a
**Dry run** control.

The read is bounded: at most 50,000 signals, in a read-only transaction with a
5-second statement limit; `truncated` and `truncated_by` say when a bound
stopped it. Repeated signals that coalescing folded into a summary have no
row of their own, so `coalesced` counts them and `lower_bound` marks the count
as a lower bound.

Client contract 1.128 adds the route and the schemas
`SecuritySignalRuleDryRunRequest`, `SecuritySignalRuleDryRun` and
`SecuritySignalRuleDryRunMatch`. No operation is tagged `client`.

**Who is affected.** Holders of `security.signals.manage`. A dry run reads the
ledger; on a large deployment prefer a short range. Each replica runs at most
two dry runs at a time and answers another with HTTP 503 and `Retry-After`.

**No action needed.** No migration and no new setting.
