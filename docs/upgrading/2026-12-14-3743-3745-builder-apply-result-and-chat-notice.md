# MCP: `builder_apply` names what it wrote, and chats without the builder module carry one more instruction line (#3743, #3744, #3745)

**What changed.**

- A successful `builder_apply` of an agent, pipeline or skill create or update
  now adds `entity_type`, `entity_id`, `op`, `link` (`/app/<agents|pipelines|skills>/all/<id>`)
  and, when the entity has a name, `tell_user` to its JSON result. Existing keys are
  unchanged. A refusal, a delete and a `project_context` apply add nothing.
- A chat that uses a model directly (no saved agent) and has neither Agent &
  Pipeline Builder nor Skills Builder selected now has one more line at the end
  of its instructions saying it cannot create or change agents, pipelines or
  skills. With only Skills Builder selected the line says agents and pipelines
  are out of reach. Chats with the unified builder selected are unchanged.

**Who is affected.** MCP clients that parse the `builder_apply` result see the
new keys. Anyone who compares the instructions an ad-hoc chat sent to the model
sees the extra line; it counts toward the model's context.

**Action required.** None. No migration and no configuration.
