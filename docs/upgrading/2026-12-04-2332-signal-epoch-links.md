# Security signal epochs open with a signed link; idle epochs rotate (#2332, ADR-0058)

**What changes.**

- Every new epoch of a security signal ledger partition starts with a link
  row (reserved type `chain.epoch_link`). It records the closed epoch's last
  hash and length and is signed with the checkpoint, epoch link and
  reference signing key (`ELITEA_SECURITY_SIGNALS_SIGNING_KEY_FILE`). The
  first signal of the epoch chains from the link. Verification checks the
  link's signature, checks the closed epoch against it while that epoch is
  stored, and accepts an epoch that retention deleted, verifying the later
  epoch from its link.
- elitea-main runs idle rotation on every replica, hourly. An open epoch
  that is past its boundary (a week for the platform partition, a calendar
  month for a project) and holds a signal is closed with its link, so
  `scheduler.security_signal_retention` deletes an idle partition's signals
  on the `security_signal` maximum. This closes the idle-partition limit of
  the #2631 note from this release (7.11.0). An epoch that holds only its
  link is never closed for idleness.
- New metrics: `elitea_security_signal_epoch_links_total` (`partition`,
  `status` = `signed` or `unsigned`) and
  `elitea_security_signal_idle_rotation_total` (`result` = `rotated`,
  `skipped`, `failed`).
- Shared migration 0306 creates `elitea_runtime.security_signal_link_cutover`
  and records, for each partition already past epoch 1, the first epoch that
  must start with a link (its open epoch plus one). The table is frozen
  after the migration. The migration is quick and idempotent. No chart value
  and no environment variable.

**Who is affected.** Every deployment with the security signal ledger.
Epochs opened before this release start with a signal and have no link. They
verify as `legacy` below the epoch that 0306 recorded for their partition.
Epochs opened from now on must start with a link.

**When the signing key is missing.** Epochs still rotate and retention still
works. The link is written `unsigned`, counted with `status="unsigned"`, the
key posture names the signing key, and verification reports the epoch as
`unsigned`, never as verified. Nothing stops.

**What to do.**

- Mount the signing key (see Security signal keys in Day-2 operations) so
  links are signed. An alert on
  `elitea_security_signal_epoch_links_total{status="unsigned"}` going up
  shows links written without it (alert on an increase: a rolled-back
  rotation can be counted twice).
- When you rotate the signing key, keep the old key in the key file until
  no epoch it signed is stored. Verification reports a link whose key id is
  no longer listed as a break.
- After the upgrade, expect idle partitions whose open epoch is already past
  its boundary to be closed within an hour, each with one link row. Those
  epochs become deletable on the maximum.
