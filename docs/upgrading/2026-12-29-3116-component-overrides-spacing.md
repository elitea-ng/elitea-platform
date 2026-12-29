# The component styles of the web theme take their spacing from the scale (#3116, ADR-0062)

**What changed.** The styles that the web theme gives to its components take each padding and gap from the spacing scale.
Before, 27 of them were lengths in rem or steps that are not on the scale.

In comfortable density these parts look different:

| Part | Before | After |
| --- | --- | --- |
| `Button` and `BaseBtn`, space between the icon and the label: `tertiary`, `elitea` (tertiary, alarm), `text` | 10 px | 8 px, as in most buttons |
| the same space in `iconLabel` | 6 px | 8 px |
| `text` button, space at the left and right of the label | 6 px | 8 px |
| small checkbox, the box that takes the click | 26 px | 30 px |
| large checkbox, the same box | 40 px | 36 px |
| badge, space at each side of the number | 4.5 px | 4 px |
| text of a table cell while it is edited, space at the left and right | 10 px | 8 px |

The height of a button and of an icon button (28 px) does not change on the web. A toggle is 28 px high; before, it was
28.8 px.

The desktop app has the same changes in the table. Its buttons have no fixed height, so `tertiary`, `elitea` and `text`
buttons are also 4 px lower there: 26 px and not 30 px with an icon, 23.6 px and not 27.6 px with only a label. This is in
the range of the other desktop controls, 22–28 px. A toggle is 28 px high there; before, it was 27.4 px.

In compact density these spacings now shrink with the rest of the page. A toggle has the height of a button, 28 px, in
compact density too. Before, it was 25.8 px.

**The loading ring.** See `2026-12-29-3116-buttons-keep-their-fill-while-they-load.md`.

**Who is affected.** Each deployment, with each brand pack: no token changes. If you compare pictures of the pages, the parts
in the table and the toggles differ.

**What to do.** Nothing.
