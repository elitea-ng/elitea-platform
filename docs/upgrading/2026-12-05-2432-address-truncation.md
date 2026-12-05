# Security signals: client addresses are shortened in the ledger (#2432, ADR-0058 E7.4)

**What changes.**

- Shared migration 0311 adds the partial index
  `elitea_runtime.security_signals_address_pending` (rows whose client
  address is not yet a /24 or /48). It is created only when the ledger
  table exists. On a large ledger the index build takes a lock on the
  table for its duration; plan the upgrade window accordingly.
- Every elitea-main replica runs an address sweeper. It shortens the clear
  client address of a ledger row to its /24 (IPv4) or /48 (IPv6) once the
  row is older than the ledger delay, in bounded batches that replicas
  share. A row in an epoch under an active legal hold waits until the hold
  is released. An address that cannot be shortened is cleared. The hash
  chain and epoch links still verify: the address is outside the chain.
- The delay is `main.securitySignals.addressTruncation.ledgerDelayHours`
  (default 24, 24 to 720). elitea-main never waits less than the longest
  registered rule window or 24 hours, and refuses to start when the value
  is shorter than the longest rule window. **The clear address lives in the
  ledger for at least that delay.**
- Saving the Security Signals key `address_truncation` as `full` now also
  raises `platform.sink_changed` (high). The signal export applies the key
  once it exports addresses (E0.8a, #2335); until then no address is
  exported.
- New metric `elitea.security_signal.address_truncated{result}`.

**Who is affected.** Every install with the security signal ledger: on the
first sweeps after the upgrade, rows older than a day lose their clear
address (the /24 or /48 stays). A truncated address is still personal
data.

**What to do.** Nothing, unless you need the clear address for longer:
then raise `ledgerDelayHours` (at most 30 days) before upgrading. Put a
legal hold on any epoch whose clear addresses you must keep before you
upgrade.
