# The Artifacts empty bucket reads the text roles (#3108, ADR-0062)

**What changed.** The empty bucket in Artifacts («No files in this bucket») now uses the shared empty state.
Its text reads `role.text`. The previous id is `text.secondary`.
Its icon reads `role.textMuted`. Before, the icon took the page text colour, `text.primary`.
The default pack colours stay the same in both schemes.

**Which ids read what.** The empty bucket reads `role.text` for its text and `role.textMuted` for its icon.
`text.secondary` and `text.primary` still paint the screens that read them.

**Who is affected.** If a deployment states `role.text` with a different colour from `text.secondary`, the empty-bucket text now follows `role.text`.
If a deployment states `role.textMuted` with a different colour from `text.primary`, the icon now follows `role.textMuted`.
A deployment that tunes only `text.secondary` or `text.primary` sees no change.
When a role is not stated, it takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.**

- State `role.text` to tune the empty-bucket text. This also changes every other screen that reads `role.text`.
- State `role.textMuted` to tune its icon. This also changes every other screen that reads `role.textMuted`.
