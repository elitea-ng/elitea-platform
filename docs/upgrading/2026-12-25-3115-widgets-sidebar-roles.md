# The sidebar reads colour roles (#3115, ADR-0062)

**What changed.** The sidebar of the web app reads the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.border` | `border.lines` | the border of the project list, the line above **Request a project** |
| `role.signal` | `text.link` | the text **Request a project** |
| `role.text` | `text.secondary` | the label of the current place in an icon row; the collapsed sidebar shows only the icon there, so no text changes today |

The previous ids still paint the screens that read them. In the sidebar the muted labels keep `text.metrics`, the dividers keep `border.sidebarDivider`, and the fills, the icons and the notifications keep their ids.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles in the sidebar. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
