# Skill import asks before it replaces, and every skill import is audited (#4508, #4509)

Contract 1.151 adds `POST /elitea_core/skill_name_check/{mode}/{project_id}` and
`POST /elitea_core/toolkit_import_check/prompt_lib/{project_id}`, optional fields
`on_conflict`, `target_id` and `expected_base` on the skill import, and
`use_existing_toolkit_id` on a toolkit entry of the agent and team import.

What changed for operators and API clients:

- A request that sends none of the new fields behaves as before.
- The audit log now records every `POST` to `/api/v2/elitea_core/skill_import/`, a
  create and a refused 409 included, not only a replace. A replace row names the
  skill and the version that saved the old text (`before-import-<date>-<time>`).
  Expect more rows from deployments that import skills often. No action is needed.
- `on_conflict=replace` needs `target_id` and `expected_base` (the `base_state` the
  name check or the 409 returned for that skill); without `expected_base` the answer
  is 400 and nothing is written. A plugin archive that replaces several skills also
  sends `expected_bases`, a JSON object of skill id to `base_state` for each other
  skill it overwrites, so every replaced skill is protected against a change made
  after the check. A change refuses the whole import with 409 `skill_target_changed`.
- A caller who may create skills but not list them gets the 409 `skill_name_exists`
  with its `code` and `error` and no `matches` or `suggested_names`.
- A skill import with `on_conflict=ask` that meets an existing name answers 409
  (`skill_name_exists`) and writes nothing. A script that wants the old behaviour
  leaves `on_conflict` out.
- No migration, no configuration.
