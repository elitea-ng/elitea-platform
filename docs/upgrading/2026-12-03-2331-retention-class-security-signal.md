# Retention class security_signal (#2331, ADR-0058)

**What changes.**

- Shared migration 0300 drops and adds again the `data_class` CHECK of
  `elitea_runtime.retention_policy` with an eighth class, `security_signal`,
  and seeds its platform row: `min_age_days` 30, keep forever, no project
  override. Once the class is enforced, a maximum can never be shorter
  than 30 days (`floor_days`). The constraint is small and the table holds one row per class
  and override, so the migration is quick. It is idempotent.
- The Data retention admin page lists **Security signals**. A maximum
  cannot be saved for it yet (the API refuses it): nothing deletes signals
  until the epoch sweeper of a later release, which also sets the 400-day
  default on a row nobody has saved.
- The admin retention API returns the class with `enforced_by` "not
  enforced yet" and `floor_days` 30.

**Who is affected.** Nobody on upgrade. Nothing is deleted. Tools that read
the retention policies list see one more class.

**What to do.** Nothing.
