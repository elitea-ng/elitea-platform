# Marketplace card uses shared colour roles (#3104, ADR-0062)

**What changed.** The Marketplace card no longer reads `background.card.gradientDark`, `border.cardsOutlinesGradient`, `background.card.hoverBorderGradient` or `background.card.hover`.
Its fill now reads `background.card.default`, its border reads `role.border`, and its hover border reads `role.borderStrong`.
It has no hover fill.

**Who is affected.** A deployment that states any of these four former ids is affected.
A deployment that tunes `border.lines`, `role.border`, `role.borderStrong` or `background.card.default` is also affected because the Marketplace card now uses these values.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.
The Marketplace card no longer follows these values.
Other cards that use the gradient surface still follow them until they move to the shared component.

**What to do.** To tune the fill, state `background.card.default`.
To tune the border, state `role.border` and give `border.lines` the same colour.
`role.border` is the row of `border.lines` on `legacy-roles.json`.
When `role.border` is not stated, a tuned `border.lines` also sets `role.border`.
To tune the hover border, state `role.borderStrong`; it has no row on `legacy-roles.json`.

In `scheme_tokens`, all three ids take a six-digit hex colour only.
These values also change other screens that read the same ids.
