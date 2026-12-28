# The application catalogue reads the text role (#3115, ADR-0062)

**What changed.** The **App Catalog** tab of the Applications page reads `role.text` for the three descriptions on a
card, for the hover colour of the **Documentation** link, and for the description in the **Request Access** dialog.
The previous id is `text.secondary`.
The default pack colours stay the same in both schemes.

**Which ids read what.** The places above read `role.text`. The name of an application on its card
keeps `text.secondary`, which its text style reads. `text.secondary` still paints the screens that read it.

**Who is affected.** If a deployment states `role.text` with a different colour from `text.secondary`, these texts now
follow `role.text`.
A deployment that tunes only `text.secondary` sees no change: when `role.text` is not stated, it takes the tuned
`text.secondary` through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the text role on this page. To keep the old colour, state `role.text` with the
colour of `text.secondary`. This also changes every other screen that reads `role.text`.
