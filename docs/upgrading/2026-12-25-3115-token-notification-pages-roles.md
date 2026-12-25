# The Personal Tokens and New Token pages read colour roles (#3115, ADR-0062)

**What changed.** The **Personal Tokens** and **New Token** pages of the settings read the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.primary` | `primary.main` | the fill of the **Create token** button when there are no tokens, and of the **Try again** button when the list does not load |
| `role.border` | `border.lines` | the line under the name, the expiration period and its value on **New Token** |
| `role.textMuted` | `text.primary` | the text of the expiration period and of its options |

The previous ids still paint the screens that read them. Here the options of the expiration period keep `background.paper`.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on these screens. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
