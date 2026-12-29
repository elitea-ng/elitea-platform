# The editor of an agent reads colour roles (#3115, ADR-0062)

**What changed.** The editor of an agent reads the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes, except three error texts. For them, `role.danger` is `#B91C1C` in light and `#F87171` in dark, where `error.main` was `#DC2626`. On the dark page `error.main` has a contrast of about 4:1, which is not sufficient for small text.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.border` | `border.lines` | the border of the test chat |
| `role.danger` | `error.main` | the size of a persona that is over the limit, on the **Persona** tab; the reason why a file is not accepted and the reason why the image model made no avatar, on the **Avatar** tab |

The previous ids still paint the screens that read them. On the **Avatar** tab, the borders of the cards keep `divider`.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`. The three error texts are the exception: `role.danger` that is not stated
takes `text.error`, not `error.main`. To keep a tuned `error.main` on them, state `role.danger` with it.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on these screens. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
