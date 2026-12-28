# The Evaluation tab of an agent reads colour roles (#3115, ADR-0062)

**What changed.** The **Evaluation** tab of an agent reads the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.textMuted` | `text.primary` | the question of an excluded case, in an opened dataset |
| `role.signal` | `text.link` | the name of a dataset, under the pointer or in keyboard focus |

The previous ids still paint the screens that read them. On this tab, the expected answer of an excluded case keeps `text.button.disabled`, and the shared icon of a dataset keeps `icon.fill.default`.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on this tab. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
