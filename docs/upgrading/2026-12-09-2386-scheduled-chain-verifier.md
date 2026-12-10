# Scheduled chain verification and the EliteaSecurityChainBroken alert (#2386, ADR-0058)

**What changed.**

- A new elitea-main routine, `main.security_chain_verifier`, verifies the
  three tamper-evident chains on a schedule: the security signal ledger, the
  security audit chain and the admin audit trail chain. It is on by default,
  runs every 15 minutes (at least one minute apart; change it on the admin
  **Schedules & Tasks** page), one replica per pass, and skips its pass while
  maintenance mode is on. Every pass checks each partition's newest rows
  (the open epoch, for the signal ledger); each partition is due for a full
  check from the UTC hour its name hashes to until one completes, so a
  missed hour (maintenance, an error, a longer schedule) is made up by the
  next pass. A pass starts checks for at most 10 minutes and leaves the
  rest to the next pass. Each check is a read-only snapshot transaction
  read in bounded pages.
- A break raises `platform.chain_broken` (`critical`, platform partition)
  with the labels `chain:`, `partition:`, `sequence:`, `epoch:` (signal
  ledger) and `reason:` on every pass while the chain stays broken. A check
  that cannot run (a database error) is logged and ends the pass in the
  routine's error outcome; it is never a break.
- `platform.chain_broken` now coalesces per hour and per break (taxonomy
  version 1.15.0): its `chain:` or `stream:`, `partition:`, `epoch:`,
  `sequence:` and `reason:` labels are part of its dedup key
  (`dedup_labels` in the listing), so the ledger keeps one row per hour for
  each break while the signal counter counts every pass. The dedup key of
  every other type is unchanged.
- A new alert, `EliteaSecurityChainBroken`, severity **critical**, in the
  PrometheusRule `<release>-security-signals`. It fires on a
  `platform.chain_broken` signal in the last 30 minutes
  (`main.securitySignalAlerts.chainBroken.window`). Until now every alert of
  this rule was `warning`.

**Who is affected.** Every install: the routine starts with elitea-main.
Installs with the Prometheus Operator rule get one more alert, the first
critical one of the security signal rule.

**What to do.** Route `severity: critical` from `<release>-security-signals`
to your on-call. A chain that is already broken on an existing install fires
the alert at the first pass after the upgrade: follow the runbook entry
EliteaSecurityChainBroken (the Security signals runbook page of the
deployment docs).
**Migration.** Shared migration 0364 creates the table
`elitea_runtime.security_chain_verifications` (one row per chain partition:
when it was last verified in full; no user id, no row content). The first
pass after the upgrade records every partition without verifying them all
in full at once. Before the migration has run, the verifier keeps verifying
each partition in full only in its own hour.
