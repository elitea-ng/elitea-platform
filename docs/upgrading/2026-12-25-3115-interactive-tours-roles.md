# The card at the end of a tour reads a colour role (#3115, ADR-0062)

**What changed.** The card at the end of an interactive tour reads a colour role in place of the previous id.
The default pack colour stays the same in both schemes.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.text` | `text.secondary` | the «Keep exploring» label on the card at the end of a tour |

The previous ids still paint the screens that read them. On these cards the titles take `text.secondary` through their text style, and the step counter, the divider and the backdrop keep their `background.interactiveTourPrompt` ids. No screen of the app mounts these cards yet.
In compact density the spacing of the cards is a quarter smaller than before; in comfortable density it is the same.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the label
above follows the role when a screen shows the card. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the role on this card. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
