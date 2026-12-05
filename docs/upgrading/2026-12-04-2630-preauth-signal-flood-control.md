# Flood control for security signals raised before sign-in (#2630, ADR-0058)

**What changes.**

- Security signals raised before the caller is authenticated are folded
  per reason and client key per second in a fixed-size table before they
  are queued: a flood costs one queue entry per key per second. The stored
  row of such an entry carries `count`, `first_seen` and `last_seen`.
- Client keys are kept at two levels (the address and its /24 for IPv4,
  the /64 and its /48 for IPv6), and the ledger takes at most 10 rows per
  dedup key and 100 rows per /24 or /48 per minute for these signals. A
  signal over a cap writes no ledger row; the detection rules and
  `elitea_security_signals_total` still count it. Signals of signed-in
  callers are never aggregated or capped.
- **The bounds are per replica:** each elitea-main replica holds its own
  table (1 024 entries per second) and its own row counts in memory, so
  the ledger takes at most the replica count times the row caps per minute.
- elitea-main's metrics port serves two more counters:
  `elitea_security_signals_capped_total{reason}` (`row_cap_key`,
  `row_cap_prefix`) and
  `elitea_security_signals_preauth_folded_total{reason}` (`key`, `prefix`,
  `overflow`), five series per replica, all from the first scrape.

**Who is affected.** Installs that read the security signal ledger or
scrape elitea-main's metrics port. A capped signal is not a dropped
signal: it does not move `elitea_security_signals_dropped_total` and
raises no `platform.signal_dropped`.

**What to do.** Nothing is required: no environment variable, Helm key or
schema changes. The values are fixed in this release; the chart values
that set them come later (E0.10b, #2635). See *Flood control before
sign-in* in the audit evidence and retention guide.
