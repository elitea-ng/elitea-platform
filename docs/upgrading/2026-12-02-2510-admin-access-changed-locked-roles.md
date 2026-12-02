# Security audit: locked roles and operator changes on admin.access.changed (#2510 prerequisite, ADR-0059)

**What changed.** Two additions to the `ai.elitea.security.v1.admin.access.changed`
event (shared 0183 outbox, `elitea.audit.v1` export), no migration:

- `details.access.locked_roles`: the roles the change touched that were locked
  built-in roles (a record in `elitea_auth.admin_role_seeds`) when it was
  made, sorted. Set on `role_assignment` (the roles assigned, removed or
  directly granted) and `role_permissions` (the role); absent when none, on
  every other kind, and on events written before this release. It is an
  optional field of `libs/jsonschema/audit/v1/event.schema.json`, so this is
  not a schema version change.
- The operator command `elitea-main admin-role` now appends
  `admin.access.changed` with the source `operator` and no actor:
  `role_assignment` for `grant` and `revoke`, `role_permissions` for `reset`.
  A revoke or reset that `--override-last-administrator` let through has
  `fields: ["override_last_administrator"]` (the `grant.changed` event says
  the same with `critical` and `override:last_administrator`).
  It still appends the `ai.elitea.security.v1.grant.changed` event it wrote
  before, in the same transaction; if either append fails the command
  changes nothing and exits `1`. Its output and other exit codes are
  unchanged (the printed event id is the `grant.changed` one).

**Who is affected.** SIEM consumers of the security audit export. A rule that
counts role changes from both `grant.changed` and `admin.access.changed` now
sees an operator change twice: build rules on `admin.access.changed` only.
A strict receiver that refuses unknown properties of `details.access` must
take the new optional `locked_roles`.

**Chain compatibility.** `locked_roles` is the last field of `details.access`
and is omitted when empty, so every event written before this release
re-encodes to the bytes it was chained with and still verifies
(`elitea-main security-audit verify`).

**Rollback.** The previous release's verifier refuses an event with a field it
does not know (a guard against a tampered row gaining a field), so after a
rollback `security-audit verify` reports a break at the first event this
release wrote with `locked_roles` (an assignment of a built-in role, a SCIM
admin-role change, or any operator command). That report is expected, not
tampering: the event at the reported position carries
`details.access.locked_roles`, and the chain verifies end to end with this
release or later. Do not act on it as an incident; re-run the verification
with this release's image (`elitea-main security-audit verify`) before
treating any break after a rollback as real.
