# Replace the legacy permissions of custom roles (#2551)

**What changed.** Two routes report and replace `runtime.plugins` and `configuration.governance` in custom
administration roles before their sunset date (ADR-0059 R4.5). `GET /api/v2/admin/access/legacy_permissions` lists
each custom role that holds one, with the narrow set that replaces it. `POST
/api/v2/admin/access/legacy_permissions/{role}/replace` removes the legacy names from the role and adds the set. The
POST is a critical action in the action table (refused during break-glass with `deny`): it needs
`configuration.roles.permissions.edit` and the `Elitea-Reason-Code` header, and it follows the rules of every role
matrix edit. The Roles tab of Access and the posture check `custom_role_legacy_permission` show the list. No migration.

**Who is affected.** Deployments with a custom role that holds a legacy name. Built-in roles are not listed and
cannot be replaced this way.

**What to do.** Read the list on the Roles tab of Access. For each role, check the proposed set, then replace it, or wait for
the sunset migration, which replaces the legacy names in every role. The proposed set can be wider than what the role used: remove what
it does not need after the replacement. See
[Replace them early in a custom role](../../apps/elitea-docs/src/content/docs/admin/users-and-roles.mdx#replace-them-early-in-a-custom-role).
