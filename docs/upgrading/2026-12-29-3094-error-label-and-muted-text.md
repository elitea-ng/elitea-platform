# Field error labels, the delete error and empty results read the brand roles (#3094, ADR-0062)

**What changed.** Five texts of the web app take their colour from another id. Before, their contrast was below 4.5 to 1.

**Which ids read what.**

| Text | Previous id | New id |
|---|---|---|
| Label of a field with an error, and its asterisk | `error.main` | `role.danger` |
| Error text in the delete dialog, and in the dialog that sets the default version of an agent | `error.main` | `role.danger` |
| Description of **No results** | `text.disabled` | `role.textMuted` |
| Label of a red `elitea` button while it is pressed | `role.textMuted` | `text.button.primary` |

The label of a `standard` text field with an error does not change: it reads `text.warningText`. The default brand pack
gives `text.warningText` and `role.danger` the same colour.

The desktop app has the same changes: its theme keeps these rules of the web theme. The mobile app does not change.

**Who is affected.** Every deployment sees the new colours. If a deployment tunes `error.main` or `text.disabled`, the
tuned colour no longer reaches the texts above. This applies to a brand pack file (`BRAND_PACK_PATH`) and to
`scheme_tokens`.

**What to do.** Do nothing when you state only `brand.hue`.

- If you tune `error.main` and want its colour on these texts, state `role.danger` in the same scheme.
- If you tune `text.disabled` and want its colour on the description of **No results**, state `role.textMuted` in the same
  scheme.
- If you tune `text.warningText`, state the same colour for `role.danger`. Then all error labels have one colour.

Each role repaints every screen that reads it. Keep the tuned ids: other screens still read them.
