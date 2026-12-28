# The run history reads a colour role (#3115, ADR-0062)

**What changed.** The run history of agents, pipelines and toolkits reads a colour role in place of a previous id.
The default pack colours stay the same in both schemes.

**Which ids read what.**

| Role | Previous id | Where |
| --- | --- | --- |
| `role.warning` | `warning.main` | in the trace of a run, the line that says a tool output arrived only in part |

The previous ids still paint the screens that read them.

**Who is affected.** If a deployment states one of these roles with a different colour from the previous id, the places
above now follow the role. A deployment that tunes only the previous id sees no change: when the role is not stated, it
takes the tuned id through `legacy-roles.json`.
This applies to a brand pack file (`BRAND_PACK_PATH`) and to `scheme_tokens`.

**What to do.** Nothing, to follow the roles on these screens. To keep the old colour, state the role with the colour of the
previous id. This also changes every other screen that reads the role.
