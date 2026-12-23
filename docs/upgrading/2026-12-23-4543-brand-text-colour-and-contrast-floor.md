# Web brand: a readable brand text colour and a contrast floor for derived colours (ADR-0062 Amendment 3)

**What changed.** The brand colour `role.primary` is a fill; it fails as text, an icon or a thin edge on the dark
surfaces. The default brand pack gains the role `role.primaryText` (28 roles, 436 ids per scheme): `#4A4DE8` on
light, `#7E91FF` on dark. No screen reads it yet, so the default look does not change.

A colour that the pack only derives (from `brand.hue`, or from a tuned `primary.main`) is now moved, in lightness
only and by the least amount, until it has the contrast that `tokens.json` promises: `role.primaryText` 4.5:1 on the
page, card and raised surfaces and under the outlined button's hover fill; `role.signal`, `role.aiText`,
`role.danger`, `role.success` and `role.warning` 4.5:1 and `role.borderStrong` 3:1, each on its own pairs. A role
that is on the legacy map (`role.signal` and `text.link`, `role.success` and `success.main`, `role.warning` and
`warning.main`, `role.danger` and `text.error`) gives its legacy id the same colour, so links and status text change
with it.

**Who is affected.** Deployments whose brand states only `brand.hue` (a client brand with a hue and no tuned
colours): their links, error, success and warning text and the `role.*` strong edges change to readable shades, for
example olive links on a yellow brand's light scheme. A value that the pack states is never changed, readable or not:
a deployment that tunes `role.*` ids or the legacy ids sees no change. The default brand and every id that the
default pack states are byte for byte the same, and the visual baselines do not move.

**Labels on a floored fill.** The floor runs before `brand.onBrand`. When the floor moves the light `role.signal` (a
yellow or green brand), it no longer resolves to the brand colour, so `brand.onBrand` no longer reaches
`role.onSignal`: that label keeps the derived colour, which reads on the floored fill. `role.onPrimary` is
unaffected. To choose the label, state `role.onSignal`. When a tuned surface lies on the far side of the colour (a
dark `role.bg` in the light scheme), the floor moves the colour the other way, and leaves it as it was when neither
direction can reach the minimum.

**Import and export.** A brand package exported before this release (27 roles, 435 ids per scheme) is still an
untouched export and imports as before. A package exported from this release, imported into an older release,
carries `role.primaryText`, which the older release does not know: it ignores the id in the browser, and the older
import counts the record as hand-tuned and pins every id. Import packages into a release that is the same or newer.

**What to do.** Nothing, unless a derived colour of your brand now looks different and you want the earlier one:
state it (`role.<name>` and its legacy id) in the brand pack and it stays as it is.
