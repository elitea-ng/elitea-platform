# Database: subject surrogates for security signals, shared migration 0295 (#2327, ADR-0058)

**What changes.**

- Shared migration **0295** creates one empty table,
  `elitea_runtime.security_signal_subjects`: the mapping from a user id to
  the random surrogate that names that user in the security signal ledger,
  with an `erasure_pending` marker and a creation time. A trigger refuses
  any change to the user id, the surrogate or the creation time of a row.
- The signal ledger now accepts a person only as a surrogate that this
  table issued, and its digests (`signal.dedup_key`, the provenance and
  evidence digests, the client key digest) only in the keyed form
  `<key id>:<64 hex characters>`.
- Nothing writes to these tables yet: ingest and the deployment key come
  with later releases. No configuration or Helm value changes.

**Who is affected.** Operators who back up, restore or clean the database by
hand, and anyone who handles personal data requests.

**What to do.**

- Nothing on upgrade: the table is new and empty, so the migration is fast
  and takes no lock on an existing table.
- Back up and restore `elitea_runtime.security_signal_subjects` together with
  `elitea_runtime.security_signals`. A ledger restored without its mapping
  rows still verifies, but its signals then resolve to nobody, as if every
  person had been erased.
- Do not delete mapping rows by hand except to erase a person: deleting a
  row is the erasure of that person's signals and cannot be undone.
