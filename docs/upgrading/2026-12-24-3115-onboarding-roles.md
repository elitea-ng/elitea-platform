# The onboarding screen reads colour roles (#3115, ADR-0062)

**What changed.** The first-run screen (`/onboarding`) reads the colour roles in place of the previous ids: the welcome
card, the tour with the tips, the full-screen tour and the line that says that the workspace is ready.
The default pack colours stay the same in both schemes.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.bg` | `background.default` | the ground of the full-screen tour and of the line «workspace is ready», and the ground below the fill of the welcome card (you see it only when `background.welcome.inner` is translucent) |
| `role.text` | `text.secondary` | the title and the message of the welcome, the text of a tip, the two arrows, the text of the line «workspace is ready» |
| `role.textMuted` | `text.primary` | the counter of the tips |

The previous ids still paint the screens that read them. On this screen the ground of the page keeps
`background.default`. The title of the full-screen tour and the heading of a tip keep `text.secondary`, which their text
styles read. The disabled arrows, the ground of the full-screen button and the ground of the header of the full-screen
tour keep their ids: no role replaces them in `legacy-roles.json`. The line below that header keeps `border.lines`.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on this screen. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
