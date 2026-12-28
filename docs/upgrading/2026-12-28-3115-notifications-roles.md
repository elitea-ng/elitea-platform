# The notification list and table read colour roles (#3115, ADR-0062)

**What changed.** The table of **Settings → Notifications Center** and the rows of the list under the bell read the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.border` | `border.lines` | the border of the table header; the line above the footer of the table |
| `role.textMuted` | `text.primary` | the text of a read notification and its date in the table; the names of the columns; the label **Rows per page** in the footer |
| `role.text` | `text.secondary` | the text of an unread notification and its date in the table; the link to an unpublished agent version; the row count in the footer |
| `role.signal` | `text.link` | the link in an unread notification |

The previous ids still paint the screens that read them. In the notifications the link of a read notification keeps `text.linkSeen`, and the lines between the rows and the fills keep their ids.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on these screens. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
