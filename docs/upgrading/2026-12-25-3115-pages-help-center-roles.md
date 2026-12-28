# The Help Center reads colour roles (#3115, ADR-0062)

**What changed.** The Help Center (`/help-center`) reads the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.text` | `text.secondary` | the introduction below the heading, the title of a card |
| `role.signal` | `text.link` | the links of a card |
| `role.textMuted` | `text.primary` | the description of a card, a link without an address, the **Latest** badge, the text of a card with no links, the info icon next to the version |

The previous ids still paint the screens that read them. On this page the title in the header and the heading of the introduction keep `text.secondary`, which their text styles read. The fills, the borders, the card icons and the focus rings keep their ids.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on this page. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
