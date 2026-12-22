# The label of a brand-coloured button follows `brand.onBrand` (#3112, ADR-0062)

**What changed.** A button with a brand-coloured fill now takes its label from
`role.onPrimary`. The previous id is `text.button.primary`. These buttons are
the contained button, the primary `elitea` button, the neutral, positive and
`maxi` buttons, and the primary icon button. The previous id of the `maxi`
label is `text.button.maxiDefault`. The send icon of the chat composer and of
the pipeline AI prompt also reads `role.onPrimary`; the previous id is
`icon.fill.send`. The start icon of the neutral and
positive buttons also reads `role.onPrimary`. The previous id is
`icon.fill.button`. `brand.onBrand` gives its colour to `role.onPrimary` when
the Primary fill is the brand colour (ADR-0062 decision 1.4). Before, these
labels did not follow `brand.onBrand`: on a light brand hue, the label stayed
near-white, at approximately 1.4:1. The default pack colours stay the same in
both schemes.

The *Create token* button of the empty token list (its *Retry* button too) and
the capability chips of a model also sit on the brand colour. Their label also
reads `role.onPrimary`. The previous value was `common.white`.

**Which ids read what.** The buttons above read `role.onPrimary` for the label
of the default, hover and pressed states, and the neutral and positive buttons
read it for the start icon. Their disabled label and start icon
still read `text.button.primary` and `icon.fill.button`; a disabled send icon
still reads `icon.fill.send`. The alarm buttons still read `text.button.primary` for
the label and `icon.fill.button` for the start icon. The sign-in page and the
mobile app still read `text.button.primary` for the label on the brand colour.

**Who is affected.** If a deployment tunes `text.button.primary`,
`icon.fill.button`, `text.button.maxiDefault` or `icon.fill.send`, the tuned colour no longer reaches the buttons above.
These buttons show `role.onPrimary`: the `brand.onBrand` colour, or white. If
a deployment states `role.onPrimary` with a different colour from
`text.button.primary`, the buttons above now follow `role.onPrimary`. A pack
that states only `brand.hue` and `brand.onBrand` sees the fix and loses
nothing. If a deployment states `brand.onBrand` and tunes the fill of a
button above (`background.button.primary.*`, `background.button.neutral.*`,
`background.button.positive.*` or `background.button.maxi.*`) to a colour other than the brand colour, the
label on that fill now follows `brand.onBrand`. This applies to a brand pack
file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.**

- If you tune `text.button.primary`, `icon.fill.button`,
  `text.button.maxiDefault` or `icon.fill.send`, also state
  `role.onPrimary` with the same colour in the same scheme.
- If you tune the fill of a button above to a colour other than the brand
  colour and state `brand.onBrand`, state `role.onPrimary` with a colour that
  reads on that fill. All the buttons above then use it.
- Keep the tuned id. The disabled labels, the alarm buttons, the sign-in page
  and the mobile app still read it.
