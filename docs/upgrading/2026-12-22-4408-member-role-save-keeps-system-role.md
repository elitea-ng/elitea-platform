# A member role save keeps the roles no client can assign

What changed: `PUT /admin/users/{mode}/{project_id}` (and the administration twin) replaces the assignable roles of the named members, as before, but it now leaves the project's internal `system` role alone. A member who holds `system` keeps it whatever `roles` says. Naming `system` for a member who does not hold it does not grant it. A request whose only role is `system` for a member who holds no other role is refused with 400 (`roles is required`), because it would empty the member's roles. The rules against escalation, for central membership and for provisional grants are unchanged. The member list `GET /admin/users/{mode}/{project_id}` also accepts an optional `search` query parameter: a case-insensitive part of the name or the email address (at most 100 characters), applied before `limit` and `offset`, with the `total` counting the matches. The parameter is not yet declared in the OpenAPI document.

Who is affected: API clients that sent only the assignable roles to change a member and relied on that to remove `system`. No migration.

What to do: nothing for clients that never touch `system`. To take `system` from a member, remove the member with DELETE and add them again with the roles they should have.
