# Saved teams of agents read colour roles (#3115, ADR-0062)

**What changed.** The **Teams** page of **Agents** and its **Edit team** dialog read the colour roles in place of the previous ids.
The default pack colours stay the same, except **Delete** in the menu of a team card: its red is darker in light and lighter in dark, so that the text reads on the menu.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.textMuted` | `text.primary` | on a team card: the description, the time of the last change, the count of the agents and the list that it opens, and **+N** after the avatars; in the **Edit team** dialog: the title **Agents** |
| `role.text` | `text.secondary` | on a team card: the name; in the **Edit team** dialog: the count of the agents and the line about their order |
| `role.danger` | `error.main` | **Delete** in the **⋯** menu of a team card. The role is the red of a text, readable on the menu: `#B91C1C` in light and `#F87171` in dark, where `error.main` was `#DC2626` |
| `role.primary` | `primary.main` | the ground of the star on the avatar of the lead |
| `role.onPrimary` | `primary.contrastText` | the star on the avatar of the lead |
| `role.border` | `border.lines` | the ring of **+N** after the avatars |

The previous ids still paint the screens that read them. On these screens, the titles and the plain text of the dialogs keep `text.secondary`,
the rows of the agents in the **Edit team** dialog keep `text.secondary`, `border.lines` and `primary.main`, and the error messages keep `error.main`.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`. The star is the exception: `primary.contrastText` is not on that map.
`brand.onBrand` gives its colour to `role.onPrimary` while that role is not stated and `role.primary` has the brand colour. If a deployment
has a light primary colour and no `brand.onBrand`, state `role.onPrimary` with a dark colour.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on these screens. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
