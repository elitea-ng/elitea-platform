# Web branding: the label of a brand-coloured button follows `brand.onBrand` (part of #3112, ADR-0062)

**What changed.** The web app takes the label of a button with a
brand-coloured fill from `role.onPrimary`, not from `text.button.primary`.
These buttons are the contained button, the primary `elitea` button, the
neutral and positive buttons, and the primary icon button. The start icon of
the neutral and positive buttons also takes `role.onPrimary`, not
`icon.fill.button`. `brand.onBrand` gives its colour to `role.onPrimary` when
the fill is the brand colour (ADR-0062 decision 1.4). Before, these labels did
not follow `brand.onBrand`: on a light brand hue, the white label had a
contrast of approximately 1.4:1.

Disabled labels and the alarm (red) buttons do not change. They keep
`text.button.primary` and `icon.fill.button`. With the product default pack,
`role.onPrimary` is white, as before, so the default look does not change.

**Who is affected.** A deployment whose brand pack tunes `text.button.primary`
or `icon.fill.button` in a scheme. The tuned colour no longer reaches the
buttons above. These buttons show `role.onPrimary`: the `brand.onBrand`
colour, or white. A pack that states only `brand.hue` and `brand.onBrand`
loses nothing.

**Action.** If your pack tunes `text.button.primary` or `icon.fill.button`,
also state `role.onPrimary` with the same colour in the same scheme. Keep the
tuned id: disabled labels and the alarm buttons still read it. The sign-in
page and the mobile app still read `text.button.primary` as the label on the
brand colour, so give the two ids the same colour.
