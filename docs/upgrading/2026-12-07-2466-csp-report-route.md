# The content security policy report route (#2466, ADR-0058)

**What changes.**

- A new public route, `POST /api/v2/telemetry/csp`, receives browsers'
  content security policy reports. It takes no credential (browsers send
  none), always answers `204`, reads at most 8 KiB, and keeps only the
  directive, the blocked host and the disposition, never the page address,
  referrer, sample or policy text.
- Each valid report becomes a `device.csp_violation` security signal (origin
  client), aggregated and capped per client address, per network and per
  replica. The type is in no detection rule count (taxonomy 1.13.0 marks it
  `uncounted`); a rule that names it is refused at start.
- Three new counters on Main's metrics listener:
  `client_telemetry_csp_reports_accepted_total`,
  `client_telemetry_csp_reports_refused_total{reason}` (`key_cap` is new: 5 reports a second per client address on each replica, before the 50-a-second route cap) and
  `client_telemetry_csp_reports_fields_dropped_total{reason}`.
- The response header that points browsers at the route comes in a later
  release (#2701), so no browser posts to it yet. No migration.

**Who is affected.** Every install.

**What to do.**

- If an edge rule (WAF, ingress) blocks unauthenticated `POST` requests
  under `/api/`, allow `POST /api/v2/telemetry/csp`.
- If you alert on new metric names or audit-taxonomy versions, add the three
  counters and expect `taxonomy_version` 1.13.0.
- Details: `apps/elitea-docs/src/content/docs/admin/enterprise-controls/client-telemetry.mdx`.
