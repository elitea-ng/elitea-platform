# The Marketplace pages read colour roles (#3115, ADR-0062)

**What changed.** The **Marketplace** page, the page of one listing and its reviews read the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes, except the heart: `role.danger` is the red of the error texts, `#B91C1C` in light and `#F87171` in dark, where `error.main` was `#DC2626`.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.bg` | `background.default` | the ground of a conversation starter on the page of an agent |
| `role.primary` | `primary.main` | the bar of each rating in the summary of the reviews |
| `role.text` | `text.secondary` | the stars that name each rating in the summary of the reviews; the welcome message of an agent, closed and opened; the letter of a listing that has no picture, on its card |
| `role.danger` | `error.main` | the heart of a like that could not be saved |

The previous ids still paint the screens that read them. On these screens, the warnings and errors of the **Hire** wizard, of the upgrade policy and of **Review update** keep `warning.main` and `error.main`.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`. The heart is the exception: `error.main` is not on that map, and `role.danger`
that is not stated takes `text.error`. To keep a tuned `error.main` on the heart, state `role.danger` with it.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on these screens. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
