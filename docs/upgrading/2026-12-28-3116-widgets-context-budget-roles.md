# The context budget of a chat reads colour roles (#3116, ADR-0062)

**What changed.** The **Context Budget** card in the participants panel of a chat, its short form when the panel is
collapsed, and the context meter in the row of each agent read the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.border` | `border.lines` | the frame of the card, the empty part of its bar and of the meter of an agent |
| `role.success` | `success.main` | the filled part of the bar and of the meters, and the line of the short form, while the context is below 90% |
| `role.text` | `text.secondary` | on the card: the title, the number of tokens, the percentage, the values in the details |

The previous ids still paint the screens that read them. The names in the details and the percentage of the short form
keep `text.default`, the fill of the card keeps `background.secondary`, and from 90% the bar, the meters and the line of
the short form keep `warning.yellow`: these ids have no role. The percentage next to the meter of an agent has the colour
of its row, as before.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on these screens. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
