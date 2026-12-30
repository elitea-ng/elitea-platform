# Dialogs, tables, lists, statuses and tags of the web app have a new look (#3120, ADR-0062)

**What changed.** The shared parts of the web app draw a quieter look. No token of the brand pack changes. The parts read
other tokens:

| Part | Before | After |
| --- | --- | --- |
| dialog, its surface | `background.tabPanel`, and `background.secondary` for the content | `background.secondary` for all of it |
| dialog, the rules above and below the content | `border.lines`, always | `role.border`, only while the content scrolls |
| status chip, fill | `role.bg` with a `role.border` outline | the colour of the status at 14 % |
| status chip, word | `role.text` | the colour of the status with 20 % of `role.text`, and with 40 % on a chosen row |
| outlined tag that cannot be pressed or removed | `background.eliteaDefault` with an outline | `role.hover` with no outline, the label in `role.textMuted` |
| chosen row of a list | `role.selected`; under the pointer `background.select.selected.hover` | `role.textMuted` at 14 % |
| chosen row of a table | `role.hover` | `role.textMuted` at 14 % |
| header of a table | `role.hover` with a `role.border` outline | no fill, one `role.border` rule under it |

A status chip, and each `Chip` that cannot be pressed or removed, has `shape.radiusSm` in place of `shape.radiusLg`. The rows of
menus and of the main navigation keep `role.selected`. A list built with `ListRows` takes the new fill, also when it stands
in a side column.

**Who is affected.** Each deployment. A brand pack that states one of the tokens in the column "Before" only for these parts
no longer changes them. Other parts of the app still read those tokens. If you compare pictures of the pages, most pages
with a table, a status or a dialog differ.

**What to do.** Nothing for the default brand. If your brand pack states its own `background.tabPanel`,
`background.eliteaDefault`, `role.selected` or `background.select.selected.hover`, look at a dialog, a table with a chosen
row and a status in both themes. To change their colours, state `background.secondary`, `role.textMuted`, `role.hover` or
the colour of the status.
