SELECT application_version.id AS application_version_id,
       application_version.application_id,
       -- the projection of the definition (frozen)
       -- ADR-0050 decision 1a: `soul` joins the object only when the version
       -- has one, so a version without a soul projects (and digests) the
       -- bytes it did before tenant migration 0160.
       (jsonb_build_object(
           'id', application_version.id,
           'application_id', application_version.application_id,
           'name', application_version.name,
           'status', application_version.status,
           'created_at', application_version.created_at,
           'agent_type', application_version.agent_type,
           'instructions', COALESCE(application_version.instructions, ''),
           'welcome_message', COALESCE(application_version.welcome_message, ''),
           'llm_settings', COALESCE(NULLIF(application_version.llm_settings::jsonb, 'null'::jsonb), '{}'::jsonb),
           'meta', COALESCE(NULLIF(application_version.meta::jsonb, 'null'::jsonb), '{}'::jsonb),
           'conversation_starters', COALESCE(NULLIF(application_version.conversation_starters::jsonb, 'null'::jsonb), '[]'::jsonb),
           'pipeline_settings', COALESCE(NULLIF(application_version.pipeline_settings::jsonb, 'null'::jsonb), '{}'::jsonb),
           'author_id', application_version.author_id,
           'tools', COALESCE((
               SELECT jsonb_agg(
                   jsonb_build_object(
                       'id', tool.id,
                       'type', tool.type,
                       'name', CASE
                           WHEN tool.type = 'application' THEN child_application.name
                           ELSE tool.name
                       END,
                       'description', tool.description,
                       'author_id', tool.author_id,
                       'settings', CASE
                           WHEN jsonb_typeof(tool.settings -> 'selected_tools') = 'array'
                            AND jsonb_array_length(tool.settings -> 'selected_tools') > 0
                           THEN tool.settings
                                || jsonb_build_object(
                                       'available_tools', tool.settings -> 'selected_tools'
                                   )
                                || CASE
                                       WHEN jsonb_typeof(application_tool_mapping.selected_tools) = 'array'
                                        AND jsonb_array_length(application_tool_mapping.selected_tools) > 0
                                       THEN jsonb_build_object(
                                           'selected_tools', CASE
                                               WHEN jsonb_array_length(selected_tools_intersection.value) > 0
                                               THEN selected_tools_intersection.value
                                               ELSE application_tool_mapping.selected_tools
                                           END
                                       )
                                       ELSE '{}'::jsonb
                                   END
                           WHEN jsonb_typeof(application_tool_mapping.selected_tools) = 'array'
                            AND jsonb_array_length(application_tool_mapping.selected_tools) > 0
                           THEN tool.settings || jsonb_build_object(
                               'selected_tools', application_tool_mapping.selected_tools
                           )
                           ELSE tool.settings
                       END,
                       'meta', tool.meta,
                       'created_at', tool.created_at,
                       'toolkit_name', CASE
                           WHEN tool.type = 'application' THEN child_application.name
                           ELSE tool.name
                       END,
                       'author', NULL,
                       'agent_type', CASE
                           WHEN tool.type = 'application'
                           THEN (
                               SELECT child_application_version.agent_type
                               FROM application_versions AS child_application_version
                               WHERE child_application_version.id = CASE
                                   WHEN tool.settings ->> 'application_version_id' ~ '^[1-9][0-9]*$'
                                   THEN (tool.settings ->> 'application_version_id')::integer
                                   ELSE NULL
                               END
                                 AND child_application_version.application_id = CASE
                                   WHEN tool.settings ->> 'application_id' ~ '^[1-9][0-9]*$'
                                   THEN (tool.settings ->> 'application_id')::integer
                                   ELSE NULL
                               END
                           )
                           ELSE NULL
                       END,
                       'online', NULL,
                       'icon_meta', NULL,
                       'variables', '[]'::jsonb,
                       'is_pinned', FALSE,
                       'indexes_count', NULL
                   )
                   ORDER BY application_tool_mapping.id
               )
               FROM entity_tool_mapping AS application_tool_mapping
               JOIN elitea_tools AS tool
                 ON tool.id = application_tool_mapping.tool_id
               LEFT JOIN applications AS child_application
                 ON tool.type = 'application'
                AND child_application.id = CASE
                    WHEN tool.settings ->> 'application_id' ~ '^[1-9][0-9]*$'
                    THEN (tool.settings ->> 'application_id')::integer
                    ELSE NULL
                END
               LEFT JOIN LATERAL (
                   SELECT COALESCE(
                       jsonb_agg(selected.value ORDER BY selected.ordinality),
                       '[]'::jsonb
                   ) AS value
                   FROM jsonb_array_elements_text(
                       CASE
                           WHEN jsonb_typeof(application_tool_mapping.selected_tools) = 'array'
                           THEN application_tool_mapping.selected_tools
                           ELSE '[]'::jsonb
                       END
                   ) WITH ORDINALITY AS selected(value, ordinality)
                   WHERE jsonb_typeof(tool.settings -> 'selected_tools') = 'array'
                     AND tool.settings -> 'selected_tools' ? selected.value
               ) AS selected_tools_intersection ON TRUE
               WHERE application_tool_mapping.entity_version_id = application_version.id
                 AND application_tool_mapping.entity_id = application_version.application_id
                 AND application_tool_mapping.entity_type = 'agent'
           ), '[]'::jsonb),
           'skills', COALESCE((
               SELECT jsonb_agg(
                   jsonb_build_object(
                       'skill_id', skill_mapping.skill_id,
                       'skill_version_id', skill_mapping.skill_version_id,
                       'name', skill.name,
                       'description', skill.description,
                       'version_name', COALESCE(skill_version.name, 'unknown'),
                       'icon_meta', CASE
                           WHEN skill_version.id IS NULL THEN 'null'::jsonb
                           ELSE COALESCE(skill_version.meta -> 'icon_meta', 'null'::jsonb)
                       END,
                       'instructions', COALESCE(skill_version.instructions, '')
                   )
                   ORDER BY skill_mapping.id
               )
               FROM entity_skill_mapping AS skill_mapping
               JOIN skills AS skill
                 ON skill.id = skill_mapping.skill_id
               LEFT JOIN skill_versions AS skill_version
                 ON skill_version.id = skill_mapping.skill_version_id
               WHERE skill_mapping.entity_version_id = application_version.id
                 AND skill_mapping.entity_type = 'agent'
           ), '[]'::jsonb),
           'tags', '[]'::jsonb,
           -- The version's AUTHORED variable list, and no longer `'[]'::jsonb`.
           --
           -- This key was hardcoded empty, and it is the SDK worker's PRIMARY
           -- variable source: at the revision
           -- `services/elitea-worker-python/elitea-sdk.lock.json` pins
           -- (elitea-sdk 0.9.8 @ b5113a12), `assistant.py:557-576` builds
           -- `prompt_variables` out of `data['variables']` -- a LIST of
           -- `{name, value}` rows -- and `:597-657` renders `instructions`
           -- through Jinja2 with that map. With the list always empty, every
           -- authored `{{name}}` reached the model UNSUBSTITUTED, as the
           -- literal `{{ name }}` its `DebugUndefined` prints.
           --
           -- The SDK's only OTHER source cannot rescue it: `assistant.py:574`
           -- guards `meta['variables']` with `isinstance(..., dict)` while
           -- this platform stores an ARRAY, so that branch never runs here.
           -- Filling THIS key is what makes substitution work against the
           -- PINNED SDK unpatched -- the worker's patch set is cherry-picked
           -- from upstream commits (`services/elitea-worker-python/
           -- Containerfile`), so a third patch would have to be landed in
           -- another repository first.
           --
           -- WHICH STORE. A version's variables have TWO of them, and this key
           -- used to read the wrong one. `p_<id>.application_variables` is the
           -- authoritative one:
           --
           --   * it is the ONLY store the legacy product has -- its
           --     `ApplicationVersion.variables` is a relationship to
           --     `ApplicationVariable`, and `update_version` dumps its payload
           --     with `exclude={'tags', 'variables', 'tools'}`, so a variable
           --     can never reach `meta` there
           --     (legacy/plugins/elitea_core/utils/application_utils.py,
           --     utils/create_utils.py);
           --   * every other reader in this repository already reads it -- the
           --     version-detail GET the agent editor reloads through
           --     (`fetchVersionDetails`), the runtime-facing
           --     `GetVersionExpanded` (`versionVariables`), and the export
           --     (`exportedVersionVariables`), which is what puts the
           --     `variables` array into a portable document at all;
           --   * so it is the store a FORKED agent has and the `meta` mirror
           --     does not: the fork copies `meta` verbatim out of the export,
           --     and an export of a legacy agent -- or of any agent this
           --     platform imported -- carries no `meta.variables` to copy.
           --     Reading the mirror alone gave every such agent an empty list.
           --
           -- `meta -> 'variables'` is a MIRROR, folded in by
           -- `internal/api/v2/applications/handler.go` (`versionFromBody`) so
           -- that endpoint's own 201 echo can report what it saved, and read
           -- as a fallback by both worker-side decoders. It is kept here as
           -- the second COALESCE branch, and ONLY as that: it is what an agent
           -- imported before `ExportImportPost` learned to write the rows has,
           -- and dropping it would take those agents' variables away a second
           -- time. Rows win whenever a version has any.
           --
           -- The fallback is type-gated rather than COALESCEd. Only an ARRAY is
           -- projected, so a `meta.variables` written as an OBJECT still
           -- projects `[]` here and is left to the two decoders that accept
           -- that spelling -- the SDK's own dict branch and the native
           -- runtime's `variables::capture_variables` -- both of which reach it
           -- through the `meta` key this projection already carries. A `meta`
           -- that is SQL NULL, jsonb `null` or any non-object yields NULL from
           -- `->`, whose `jsonb_typeof` is NULL and therefore not `'array'`, so
           -- it takes the same empty branch instead of erroring.
           --
           -- `{name, value}` and not the `{id, name, value}` that
           -- `GetVersionExpanded` emits: it is the shape the fallback branch
           -- carries, and one key set for both branches is what stops a worker
           -- seeing two different documents for the same agent. `value` is
           -- COALESCEd to '' because the column is nullable and both decoders
           -- type it as a string.
           'variables', COALESCE(
               (
                   SELECT jsonb_agg(
                       jsonb_build_object(
                           'name', authored_variable.name,
                           'value', COALESCE(authored_variable.value, '')
                       )
                       ORDER BY authored_variable.id
                   )
                   FROM application_variables AS authored_variable
                   WHERE authored_variable.application_version_id = application_version.id
               ),
               CASE
                   WHEN jsonb_typeof(application_version.meta::jsonb -> 'variables') = 'array'
                   THEN application_version.meta::jsonb -> 'variables'
                   ELSE '[]'::jsonb
               END
           )
       ) || CASE
           WHEN jsonb_typeof(application_version.soul) = 'object'
           THEN jsonb_build_object('soul', application_version.soul)
           ELSE '{}'::jsonb
       END)::text AS application_version_details_json
       -- end of the projection
-- The definition of a version as the server before the switch read it, for the
-- numeric database: the text that the old digests were computed over. It is a
-- frozen copy, taken from the query of the server before it moved to GUIDs
-- (ResolveCurrentApplicationVersionDetails). The database it reads never
-- changes shape again, so the copy cannot drift. $1 is the version, $2 the
-- application.
FROM application_versions AS application_version
WHERE application_version.id = $1::integer
  AND application_version.application_id = $2::integer;

