# The goal check under an answer reads colour roles (#3115, ADR-0062)

**What changed.** The goal check under an answer, in **Chat** and in **Local work**, reads the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes, except the words and the icon of a blocked goal check (**Blocked on: …**). There, `role.danger` is `#B91C1C` in light and `#F87171` in dark. Before, `error.main` was `#DC2626` in both. On the dark page `error.main` has a contrast of about 4:1, which is not sufficient for small text.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.success` | `success.main` | the icon of a goal that is met (**Done · 3 of 3 checks**) |
| `role.danger` | `error.main` | the words and the icon of a blocked goal check |
| `role.text` | `text.secondary` | the words of the other goal checks: **Done**, **Not done yet**, **Not checked** |

The previous ids still paint the screens that read them. The icons of **Not done yet** and **Not checked** keep `text.metrics`.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`. The words and the icon of a blocked goal check are the exception: `role.danger` that is not stated
takes `text.error`, not `error.main`. To keep a tuned `error.main` on them, state `role.danger` with it.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on these screens. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
