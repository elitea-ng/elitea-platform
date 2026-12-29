# Field error labels, the delete error and empty results read the brand roles (#3094, ADR-0062)

**What changed.** Some texts of the web app take their colour from another id. Before, each of them had a contrast below 4.5 to 1
in at least one of the two themes, except the label of a `standard` text field.

**Which ids read what.**

| Text | Previous id | New id |
|---|---|---|
| Label of a field with an error, and the asterisk of each field | `error.main` | `role.danger` |
| Label of a `standard` text field with an error | `text.warningText` | `role.danger` |
| Error text in the delete dialog, and in the dialog that sets the default version of an agent | `error.main` | `role.danger` |
| Description of **No results** | `text.disabled` | `role.textMuted` |
| Label of a red `elitea` button while it is pressed | `role.textMuted` | `text.button.primary` |

The label of a `standard` text field looks the same: the default brand pack gives `text.warningText` and `role.danger` the
same colour. The text under a field with an error still reads `text.warningText`.

The desktop app has the same changes: its theme keeps these rules of the web theme. The mobile app does not change.

**Who is affected.** Every deployment sees the new colours. If a deployment tunes `error.main`, `text.disabled` or
`text.warningText`, the tuned colour no longer reaches the texts above. This applies to a brand pack file (`BRAND_PACK_PATH`) and to
`scheme_tokens`.

**What to do.** Do nothing when you state only `brand.hue`.

- If you tune `error.main` and want its colour on these texts, state `role.danger` in the same scheme.
- If you tune `text.disabled` and want its colour on the description of **No results**, state `role.textMuted` in the same
  scheme.
- If you tune `text.warningText`, state the same colour for `role.danger`. Then the label of a field and the text under it
  have one colour.

Each role repaints every screen that reads it. Keep the tuned ids: other screens still read them.
