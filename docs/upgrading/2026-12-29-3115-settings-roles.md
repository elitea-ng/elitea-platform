# The settings read colour roles (#3115, ADR-0062)

**What changed.** The pages of the settings read the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes, except four error texts. The row of `role.danger` names them. There, `role.danger` is `#B91C1C` in light and `#F87171` in dark. Before, `error.main` was `#DC2626` in both. On the dark page `error.main` has a contrast of about 4:1, which is not sufficient for small text.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.text` | `text.secondary` | the text of an empty list of webhooks, action rules and memories; the description in the dialogs of a webhook, a memory and a model request, and the help under a field of an action rule; the pages of the list of secrets; the e-mail and the roles of a member; the name, the initials and the values of the profile; the name of a sound setting; the title of the dialog of a new token and of an empty project context; the initial and the number of teammates of the project |
| `role.danger` | `error.main` | the note under a credential that is not chosen, in the dialog of a DB action rule; the counter of the project context, when the text is at its limit; the text of a list of secrets that does not load; the text of a voice that does not play |
| `role.textMuted` | `text.primary` | the labels of the profile; the label of the teammates in **General**; the name of a member; the counter of the project context |
| `role.bg` | `background.default` | the ring round the edit button on the icon of the project |
| `role.border` | `border.lines` | the line under the connection of the project and under the header of its code example, in the dialog of a new token, and under the header of the IDE settings |

The previous ids still paint the screens that read them. On the settings, the lines between the rows of the profile keep `border.table`, and the description of an empty project context keeps `text.metrics`.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change. A role that is not stated
takes the tuned id through `legacy-roles.json`. The four error texts are the exception: `role.danger` that is not stated
takes `text.error`, not `error.main`. To keep a tuned `error.main` on them, state `role.danger` with it.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on these screens. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
