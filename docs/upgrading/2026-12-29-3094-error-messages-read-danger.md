# Error messages read `role.danger` (#3094, ADR-0062)

**What changed.** A text of the web app that is painted with the error colour (`Typography` or `Link` with
`color="error"`) takes its colour from another id. Before, it had the red of a fill, and its contrast on the dark page
was 4.04 to 1.

**Which ids read what.**

| Text | Previous id | New id |
|---|---|---|
| Error message on a page, on a card or in a dialog | `error.main` | `role.danger` |

The line of a red link changes with its label. A text that its screen paints with `error.main` in its own style does
not change. Red buttons, chips, icons and filled alerts do not change. The desktop app has the same change: its theme
keeps this rule of the web theme. The mobile app does not change.

**Who is affected.** Every deployment sees the new red. If a deployment tunes `error.main`, the tuned colour no longer
reaches these texts. This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`. If a deployment
tunes `text.error` and does not state `role.danger`, these texts now have the colour of `text.error`, because
`role.danger` takes it.

**What to do.** Do nothing when you state only `brand.hue`. If you tune `error.main` and want its colour on error
messages, state `role.danger` in the same scheme.

`role.danger` repaints every screen that reads it. Keep the tuned `error.main`: other screens still read it.
