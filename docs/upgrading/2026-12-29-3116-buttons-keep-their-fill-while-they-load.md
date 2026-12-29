# A button that loads keeps its fill, and its ring has the brand colour (#3116, ADR-0062)

**What changed.** The look of a button (`Button`, `BaseBtn`) that shows a progress ring. This replaces the section "The
loading ring" of `2026-12-29-3116-component-overrides-spacing.md`.

| Button | Before | After |
|---|---|---|
| Filled (`contained`, `alarm`, `neutral`, `positive`, `maxi`, `elitea` primary and alarm), with a ring | the grey disabled fill, ring in `role.text` | its own fill and label, ring in the colour of the label |
| Each other button with a ring | ring in `role.text` | ring in `role.primaryText`, the brand colour as a thin line |
| A ring in the centre of a button | the label can be seen below the ring | only the ring |
| `alarm`, `neutral`, `positive` with an icon | no space between the icon and the label | 8 px, as in the other buttons |

A disabled button with no ring stays grey. The height of a button does not change. The desktop app has the same change.
The mobile app does not change.

**Who is affected.** Each deployment, with each brand pack: no token changes. A pack that tunes `role.primaryText` also
tunes the ring. If you compare pictures of the pages, buttons with a ring and the buttons in the last row differ.

**What to do.** Nothing.
