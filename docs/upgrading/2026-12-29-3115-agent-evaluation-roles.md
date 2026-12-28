# The Evaluation tab of an agent reads colour roles (#3115, ADR-0062)

**What changed.** The **Evaluation** tab of an agent reads the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes, except six error texts: `role.danger` is `#B91C1C` in light and `#F87171` in dark, where `error.main` was `#DC2626`. On the dark page `error.main` has a contrast of about 4:1, which is not sufficient for small text.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.textMuted` | `text.primary` | the question of an excluded case, in an opened dataset |
| `role.signal` | `text.link` | the name of a dataset, under the pointer or in keyboard focus |
| `role.danger` | `error.main` | in the trajectory of a run: a step that failed, a case that ended at a limit (in two places), the number of broken path rules and each broken rule; in **Enhance with AI**: a change that was not saved |

The previous ids still paint the screens that read them. On this tab, the expected answer of an excluded case keeps `text.button.disabled`, and the shared icon of a dataset keeps `icon.fill.default`. Its other error texts keep `error.main`.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`. The six error texts are the exception: `role.danger` that is not stated
takes `text.error`, not `error.main`. To keep a tuned `error.main` on them, state `role.danger` with it.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on this tab. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
