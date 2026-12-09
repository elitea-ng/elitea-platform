# Toolkit attachments: one stored entity type, and tenant migration 0259 (#3349)

**What changes.**

- The toolkit relation route (`PATCH /elitea_core/tool/prompt_lib/{project}/{toolkit}`
  with `has_relation`) now stores every attachment with `entity_type` `agent`,
  for agents and pipelines alike, whatever `entity_type` the request carries.
  It used to store the value it was sent, and a run reads only `agent`
  attachments, so a toolkit attached with `pipeline` was listed by the editor
  and missing from every run (a toolkit node then refused to start).
- Importing and forking agents now store `agent` too. They stored
  `application`, so an imported or forked agent ran without its toolkits.
- Tenant migration 0259 (data only) rewrites every `entity_tool_mapping` row
  whose `entity_type` is not `agent` to `agent`, in every project schema. Where
  a version has more than one row for the same toolkit, one row survives (the
  `agent` row if there is one) and the others are deleted, because they would
  collide with `_entity_tool_unique`. The survivor takes the tool selection
  (`selected_tools`) of the most recently written of those rows, so the
  selection a user saved last is kept. The migration is idempotent.

**Who is affected.** Projects with agents or pipelines whose toolkits were
attached through the API with an `entity_type` other than `agent`, and projects
with imported or forked agents. After the upgrade those toolkits are part of the
run: an agent or pipeline may call a toolkit it silently lacked before.

**What to do.** Nothing is required. If you want to see what the migration will
change, count the rows before upgrading:
`SELECT entity_type, count(*) FROM p_<id>.entity_tool_mapping WHERE entity_type <> 'agent' GROUP BY 1;`.
API clients may keep sending `entity_type`; it is no longer read.
