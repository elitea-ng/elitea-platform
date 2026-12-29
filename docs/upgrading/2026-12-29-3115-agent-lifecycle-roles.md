# The lifecycle menu and the Import dialog read colour roles (#3115, ADR-0062)

**What changed.** The **⋮** menu of an agent or a pipeline and the **Import** dialog read the colour roles in place of the previous ids.
The default pack colours stay the same in both schemes.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.text` | `text.secondary` | in the **⋮** menu: the name of a group; in the **Import** dialog: the line above the name, the description, the model, the label of a count and the reason why the import waits |
| `role.textMuted` | `text.primary` | in the **Import** dialog: the name of the agent or the team and the value of a count |
| `role.border` | `border.lines` | in the **Import** dialog: the border of a count |

The previous ids still paint the screens that read them. In the **Import** dialog, the background of a count keeps `background.card.default`.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on these screens. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
