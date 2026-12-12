# Empty states on list pages read the text role (#3107, ADR-0062)

**What changed.** The Agents, Pipelines, Skills, Toolkits, Credentials, and Teams list empty states now read `role.text` for both texts.
The rail tags panel uses the same empty state.
The previous title id is `text.secondary`.
The previous description id is `background.tooltip.default`.
The default pack colours stay the same in both schemes.

**Which ids read what.** These empty states read `role.text` for both texts.
`background.tooltip.default` still paints tooltips. `text.secondary` still paints the screens that read it.

**Who is affected.** A deployment that tunes `background.tooltip.default` no longer sets the empty-state description with that id.
If a deployment states `role.text` with a different colour from `text.secondary`, the title now follows `role.text`.
When `role.text` is not stated, it takes a tuned `text.secondary` through `legacy-roles.json`.
So a deployment that tunes only `text.secondary` sees no change in the title, but the description now follows that tuned colour instead of `background.tooltip.default`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.**

- State `role.text` to tune empty-state text. This also changes every other screen that reads `role.text`.
