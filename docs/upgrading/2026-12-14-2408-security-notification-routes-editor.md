# Security signal notification routes API and editor (#2673)

**What changes.** Five new admin routes read and change the security signal
notification routes: `GET /api/v2/admin/security_signal_routes` and
`GET /api/v2/admin/security_signal_routes/{route_id}` (`security.signals.view`),
and `POST /api/v2/admin/security_signal_routes`,
`PUT /api/v2/admin/security_signal_routes/{route_id}` and
`DELETE /api/v2/admin/security_signal_routes/{route_id}`
(`security.signals.manage`, refused under a break-glass elevation). The
console edits them under **Notification routes** on the Security signals
**Rules** tab.

The default route cannot be deleted, switched off, left without recipients,
moved to another permission, limited to projects or categories, or made to
drop the floor types (HTTP 409). Deleting, switching off or emptying a route
raises `platform.control_disabled` with `route_removed`; narrowing one raises
it with `route_narrowed`. Every write writes a `config.changed` security audit
event naming the route and the changed fields, never the recipients.

Client contract 1.128 adds the routes and the schemas `SecuritySignalRoute`,
`SecuritySignalRouteList`, `SecuritySignalRouteWrite` and
`SecuritySignalRouteRecipients`. No operation is tagged `client`.

**Who is affected.** Holders of `security.signals.manage` (`super_admin` and
`admin` by default) can now change routes. A detection-monitoring rule on
`platform.control_disabled` sees the two route change kinds when a route is
narrowed or removed.

A route read names the recipients' user ids only to a holder of
`security.signals.manage`; a reader gets `user_count` instead.

**No action needed.** No migration and no new setting; the routes table
already exists.
