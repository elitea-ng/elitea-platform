# Outlined buttons and buttons in alerts read the brand roles (#3094, ADR-0062)

**What changed.** Three button looks have new colour ids.

| Button | Part | Previous id | New id |
|---|---|---|---|
| Outlined, primary | label | `primary.main` | `role.text` |
| Outlined, primary | edge | `primary.main` | `role.borderStrong` |
| Outlined, error | label and edge | `error.main` | `role.danger` |
| Text, `color="inherit"` | label | `text.default`, and `text.primary` when pressed | the colour of the surface, for example the text of the alert |
| Text, `color="inherit"` | hover and pressed fill | `background.button.secondary.default` and `.pressed` | `role.hover` |

The hover fill of the two outlined buttons is `role.hover`. Before, it was a
tint of the label colour. The desktop app uses the same buttons. The mobile app
does not change.

**Who is affected.** Every deployment sees the new colours. An outlined button
no longer shows the brand hue in its label. If a deployment tunes
`primary.main`, `error.main`, `text.default` or
`background.button.secondary.default`, the tuned colour no longer reaches the
buttons above. This applies to a brand pack file (`BRAND_PACK_PATH`) and to
`scheme_tokens`.

**What to do.** Nothing, when you state only `brand.hue`. To give these buttons
your own colours, state `role.text`, `role.borderStrong`, `role.danger` or
`role.hover` in `scheme_tokens`. Each role repaints every screen that reads it.
Keep the tuned ids: other screens still read them.
