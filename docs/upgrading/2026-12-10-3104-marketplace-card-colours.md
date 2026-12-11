# Marketplace card uses shared colour roles (#3104, ADR-0062)

**What changed.** The Marketplace card no longer reads `background.card.gradientDark`, `border.cardsOutlinesGradient`, `background.card.hoverBorderGradient` or `background.card.hover`.
It now draws through the shared `Card`: its fill reads `background.card.default`, its 1px border reads `role.border`, and its hover border reads `role.borderStrong`.
It has no hover fill.

**Which ids read what.**
The Marketplace card reads `role.border` and `role.borderStrong`.
The Agents, Teams, blueprint and entity cards read the same two ids since #3103 (see `2026-12-10-3103-card-border-roles.md`).
Most other screens still read `border.lines` for their hairlines, and some read `border.hover` for control boundaries. They do not read `role.border`.

**Who is affected.** A deployment that states any of the four former ids, or that tunes `border.lines`, `role.border`, `role.borderStrong` or `background.card.default`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.
The Marketplace card no longer follows the four former ids.

**What to do.**
- To tune the card fill, state `background.card.default`.
- To tune the card border, state `role.border`. Setting `border.lines` alone also works: when `role.border` is not stated, a tuned `border.lines` sets it (`border.lines` is the row of `role.border` on `legacy-roles.json`). Set `border.lines` as well when you want the other screens that read it to match the card.
- To tune the hover border, state `role.borderStrong`. It has no row on `legacy-roles.json`, so `border.hover` does not reach it.

In `scheme_tokens`, these ids take a six-digit hex colour only. They also change every other screen that reads the same ids.
