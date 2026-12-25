# The offline brand previewer reads colour roles (#3116, ADR-0062)

**What changed.** The offline previewer of a branding package reads the colour roles in place of the previous ids: the page
itself and the two samples of the app, light and dark. It is the file `preview/app.html` of the package.
The default pack colours stay the same in both schemes.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.bg` | `background.default` | the ground of the page and of each sample |
| `role.textMuted` | `text.primary` | text that has no colour of its own, on the page and in each sample |
| `role.border` | `border.lines` | in a sample: its frame, the lines of the browser tab and of the sidebar, the frame of the answer; on the page: the drop zone, the hue picker and the frames of the swatches |
| `role.primary` | `primary.main` | in a sample: the square that stands for a missing favicon |

The headings keep `text.secondary`, which their text styles read. The swatches below a sample and the contrast check keep
the previous ids: **Background** shows `background.default`, **Text** shows `text.primary`, **Primary** shows
`primary.main`. The tab, the cards, the sidebar items and the two chat messages in a sample keep their own background
ids: `legacy-roles.json` has no role for them.

**Who is affected.** A brand pack that states one of these roles with a different colour from the previous id: the sample
now shows the colour of the role, and the swatch shows the colour of the previous id. The README of the package tells you
to give both the same colour, and then nothing changes. A pack that tunes only the previous id sees no change: when the
role is not stated, it takes the tuned id through `legacy-roles.json`. The page itself always has the colours of the
default pack that the image was built with.

**What to do.** Nothing. A package that you exported before keeps its previewer; export it again to get the new one.
