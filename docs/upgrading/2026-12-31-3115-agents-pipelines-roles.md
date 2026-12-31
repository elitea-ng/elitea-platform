# The agents, the pipelines and the toolkits read colour roles (#3115, ADR-0062)

**What changed.** The pages of agents, pipelines and toolkits read the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes, except these texts and icons, which get more contrast:

- Errors that read `error.main` now read `role.danger`: `#DC2626` becomes `#F87171` in dark and `#B91C1C` in light. These are
  the errors of a state variable name, of a node in YAML and of a SharePoint sign-in. The mark of a
  failed index changes too.
- Actions that read `primary.main` now read `role.primaryText`: `#4A4DE8` becomes `#7E91FF` in dark. Light does not change.
  These are an active control of the canvas and the spinner of a running node. Some
  actions under the pointer change too.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.text` | `text.secondary` | the names and the values in the pipeline editor, the titles in the dialogs of an agent, the actions of a toolkit |
| `role.primaryText` | `primary.main` | the controls of the canvas, the spinner of a running node; under the pointer, the plus of a node and the actions of a trigger |
| `role.dangerFill` | `error.main` | the border of a failed index and of a state variable with an error |
| `role.border` | `border.lines` | the borders of the panels, the menus, the fields and the dialogs in the pipeline editor, of the tool cards of an agent and of the test panel of a toolkit |
| `role.primary` | `primary.main` | the lines between nodes, the border of a selected or a running node, a field in focus, **Send** of the AI assistant |
| `role.primaryPressed` | `primary.pressed` | the prompt of the AI assistant in focus, an active button of a state variable, the edge of the state panel while it is dragged |
| `role.danger` | `text.error`, `error.main` | the errors of a node, of a state variable name and of a SharePoint sign-in, the mark of a failed index |
| `role.bg` | `background.default` | the window and the prompt of the AI assistant, the table of the OpenAPI actions |
| `role.textMuted` | `text.primary` | the prompt of the AI assistant, the labels in the review of a generated agent, the version of an agent, the description of a tool |
| `role.warning` | `warning.main` | a node that is not configured, the notice when a version becomes the default, a version that is not valid, a stopped index |

The previous ids still paint the screens that read them.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`. The texts and icons of the list above are the exception. `role.danger` that is
not stated takes `text.error`, not `error.main`. To keep a tuned `error.main` on them, state `role.danger` with it.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on these screens. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
