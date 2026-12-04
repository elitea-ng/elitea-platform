# Web: Settings › Personal tokens on the shared table (#3098, ADR-0062 decision 4)

**What changed.** The Personal tokens table (`/settings/tokens`) moves onto
the shared table `GridTable`. The table no longer reads `border.table` (the
header divider) and `action.hover` (the hovered row). They are not on
`apps/elitea-web/src/shared/brand/tokens/legacy-roles.json`. `role.border`
now paints the divider and `role.hover` the hovered row.

**Who is affected.** A deployment that tuned `border.table` or `action.hover`
in its brand pack no longer sees that value on this table. With the default
pack, `border.table` and `role.border` have the same value.

**What to do.** If you tuned one of these ids, state `role.border` or
`role.hover` in `scheme_tokens` instead. `role.border` is the row of
`border.lines` on `legacy-roles.json`, so a stated `role.border` also
repaints what reads `border.lines`. In `scheme_tokens`, `role.hover` takes a
six-digit hex colour only, so a tuned one is opaque.
