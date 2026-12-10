# Shared Card and card surface read the border roles (#3103, ADR-0062)

**What changed.** The shared `Card` (`shared/ui/card`) and `cardSurfaceSx` (the Agents and Teams cards, the blueprint gallery and the entity cards) now read the same two ids.
The hairline border reads `role.border`. The hover border reads `role.borderStrong`.
Before, `cardSurfaceSx` read `border.lines` and `border.hover`. At the default pack the colours are the same, so nothing changes there.
The public skill catalogue now draws its cards with the shared `Card`: a 1px border and a hover lift replace the MUI outlined card and its hover fill, and the keyboard focus ring is drawn around the whole card.

**Who is affected.** A deployment that tunes `border.hover` and not `role.borderStrong`: the Agents, Teams, blueprint and entity cards no longer follow `border.hover` on hover.
A deployment that tunes `border.lines` is not affected, because `role.border` takes a tuned `border.lines` when `role.border` is not stated (`legacy-roles.json`).
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** To keep a tuned card hover border, state `role.borderStrong` with the same colour. `role.borderStrong` has no row on `legacy-roles.json`, so `border.hover` does not reach it.
In `scheme_tokens`, the id takes a six-digit hex colour only. It also changes the other screens that read `role.borderStrong`.
