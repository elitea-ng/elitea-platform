# The analytics page and the audit date fields read colour roles (#3115, ADR-0062)

**What changed.** Settings → **Analytics** reads the colour roles in place of the previous ids, on every tab and on the
pages of one agent, one tool and one user. The date fields of the **Audit Trail** page in the admin console are the same
part, so they change too. The default pack colours stay the same in both schemes.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.text` | `text.secondary` | titles, values of the tiles, names and numbers in the lists and tables, tooltips of the charts |
| `role.textMuted` | `text.primary` | lines and labels of the chart axes, the counts in the two lists on the page of a user |
| `role.border` | `border.lines` | the frame of the project name, the line below a closed date field |
| `role.primary` | `primary.main` | the line below an open date field |
| `role.signal` | `text.link` | calculations and data sources on the **Guide** tab |

The previous ids still paint the screens that read them. The title of the **Analytics** page keeps `text.secondary`,
which its text style reads.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on these pages. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
