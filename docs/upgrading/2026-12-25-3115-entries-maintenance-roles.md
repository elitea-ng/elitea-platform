# The maintenance page reads colour roles (#3115, ADR-0062)

**What changed.** The standalone maintenance page (`dist/maintenance`) reads the colour roles in place of the previous ids.
The default pack colours stay the same.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.bg` | `background.default` | the background of the page |
| `role.text` | `text.secondary` | the wordmark of the logo, the headline, the text or message of the operator, the text of the tips |
| `role.signal` | `text.link` | the two links of the tips, before a visit |

The previous ids still paint the screens that read them. On this page the two cards, the visited links and the build-time dates and message keep their ids.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on this page. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
