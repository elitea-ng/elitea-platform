# Outlined buttons and buttons in alerts read the brand roles (#3094, ADR-0062)

**What changed.** The outlined button and the text button with
`color="inherit"` take their colours from the brand roles. Before, their labels
had a contrast of 1.9:1 to 4.0:1 on the dark theme.

**Which ids read what.**

| Button | Part | Previous id | New id |
|---|---|---|---|
| Outlined, primary | label | `primary.main` | `role.primaryText` |
| Outlined, primary | edge | `primary.main` at 50% opacity | `role.borderStrong` |
| Outlined, error | label | `error.main` | `role.danger` |
| Outlined, error | edge | `error.main` at 50% opacity | `role.danger` |
| **Agent stopped** chip | label and edge | `error.main` | `role.danger` |
| Text, `color="inherit"` | label | `text.default`, and `text.primary` when pressed | the colour of the surface, for example the text of the alert |
| Text, `color="inherit"` | hover and pressed fill | `background.button.secondary.default` and `.pressed` | `role.hover` |

The hover fill of the two outlined buttons is
`background.button.secondary.default`. Before, it was a tint of the label
colour. The desktop app uses the same buttons. The mobile app
does not change.

**Who is affected.** Every deployment sees the new colours. An outlined button
shows the brand colour in its label, at a readable contrast. If a deployment tunes
`primary.main`, `error.main`, `text.default` or
`background.button.secondary.default`, the tuned colour no longer reaches the
buttons above. This applies to a brand pack file (`BRAND_PACK_PATH`) and to
`scheme_tokens`.

**What to do.** Do nothing when you state only `brand.hue`.

- If you tune `primary.main` and want its colour on outlined buttons, state
  `role.primaryText` (label) and `role.borderStrong` (edge) in the same scheme.
- If you tune `error.main` and want its colour on outlined red buttons, state
  `role.danger` in the same scheme.
- If you tune `text.default`, `text.primary` or
  `background.button.secondary.*`, a button in an alert now follows the text of
  the alert. State `role.hover` to change its hover and pressed fill.

Each role repaints every screen that reads it. Keep the tuned ids: other screens
still read them.
