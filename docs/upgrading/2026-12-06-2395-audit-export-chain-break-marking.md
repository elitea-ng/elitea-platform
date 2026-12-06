# Audit export: chain breaks are marked with `chain.status`, the export keeps sending (#2395, ADR-0058)

**What changes.**

- Shared migration 0317 adds two nullable columns to
  `elitea_runtime.audit_export_cursors`, `last_chain_sequence` and
  `last_chain_hash` (the chain position and hash of the last row a sink
  received, where one position covers one chain), with a `NOT VALID` check
  constraint. It also adds the table `elitea_runtime.audit_export_chain_state`,
  one row per chain break or position the export cannot vouch for, per stream
  and chain partition, with its reason and whether its signal was stored
  (`signal_raised`). No existing row is rewritten.
- Before it sends a batch, the audit export now checks that each chained
  event links to the stored row before it in its partition. On a break it
  records the break, raises one `platform.chain_broken` signal (severity
  `critical`) in the same transaction, and **keeps sending**. If the signal
  cannot be stored then (the signal key is missing, or the ingester is not
  running), the break is still recorded and marked, and a later batch raises
  the signal once it can.
- The envelope's `chain` object can carry a new key, `status`:
  `broken_since=<sequence>` on the first event outside the chain and on every
  later event of that partition, or `unverifiable_since=<sequence>` where the
  export cannot vouch for the chain (a security signal epoch whose opening
  link is unsigned or signed with a key the replica does not hold, or a row
  whose predecessor retention deleted). An unverifiable position raises no
  signal. The schema `elitea.audit.v1` allows both, with the pattern
  `^(broken_since|unverifiable_since)=[1-9][0-9]{0,18}$`. OTLP records carry
  the attribute `elitea.audit.chain.status` when set; in the OCSF form the
  value is in `unmapped.chain`.

**Who is affected.** Installs with the audit export on. Nothing changes while
every chain holds: events without a break carry no `status` key.

**What to do.**

- Make your SIEM parser accept the new `chain.status` key and both value
  prefixes; an exact allow-list of `chain` keys drops these events.
- Alert on `chain.status` (or on the `platform.chain_broken` signal, when the
  signal export is on) and follow the security signals runbook.
- Signing keys for the security signal ledger (the key bootstrap) let the
  export verify epoch links; without them signal events of a new epoch read
  `unverifiable_since`, never intact.
