# Audit Trail: export of the filtered rows (#2419, ADR-0058)

**What changed.** `GET /api/v2/elitea_core/audit_export/administration`
(client contract 1.78) returns the Audit Trail rows of the given filters as a
CSV or JSON file, at most 100 000 rows, and the Audit Trail page gains an
**Export** button. It is gated on `models.admin.audit_trail.view`, like the
other Audit Trail reads; no permission or migration is added.

**Who is affected.** Holders of `models.admin.audit_trail.view` (by default
`super_admin`, `admin` and `security_auditor`) can now download the trail.
Every export writes an audit event (action `audit.export`, entity type
`audit_trail`) before the file is sent, and is refused with `503` when that
event cannot be written. A SIEM rule or a report that counts `api` events sees
these rows.

A client of the API reads `X-Audit-Export-Rows` for the number of rows the
file holds and `X-Audit-Export-Truncated` / `X-Audit-Export-Total` for a file
cut at the cap. A read that fails after the first byte resets the connection
rather than ending the file early.

**What to do.** Nothing to keep working. If your audit process treats a bulk
download of the trail as an event to review, alert on action `audit.export`.
