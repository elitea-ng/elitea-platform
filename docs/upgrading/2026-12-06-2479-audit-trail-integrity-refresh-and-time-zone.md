# Audit Trail: Verify integrity, Refresh moves relative windows, heatmap time zone (#2479, ADR-0058)

**What changes.**

- The Audit Trail page shows **Verify integrity** to operators whose
  capability document holds the audit trail permission. It calls the
  existing `verifyAuditChain` route (gated on
  `models.admin.audit_trail.view`), only on a click, at most 100,000 rows per
  click. No new route and no new permission.
- **Refresh** re-runs an active quick preset against the current time.
- `getAuditSpanHeatmap` and `getAuditTraceHeatmap` take an optional `tz` (an
  IANA zone name, at most 64 characters). For day buckets (windows over 30
  days) the buckets are local days in that zone; shorter buckets are
  unchanged. An unknown zone answers 400. The web app sends the browser's
  zone. Client contract 1.77.

**Who is affected.** Operators of the Audit Trail page, and API callers of
the two heatmap reads who pass `tz`. A caller that does not send `tz` sees no
change.

**What to do.** Nothing. If you script the heatmap reads and want local-day
columns, pass `tz`.
