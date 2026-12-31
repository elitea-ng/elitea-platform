-- name: ResolveCurrentApplicationTurn :one
SELECT conversation.id AS conversation_id,
       author_participant.id AS author_participant_id,
       target_participant.id AS target_participant_id,
       (target_participant.entity_meta ->> 'id')::uuid AS application_id,
       (target_participant.entity_meta ->> 'project_id')::uuid AS application_project_id,
       (target_mapping.entity_settings ->> 'version_id')::uuid AS application_version_id,
       COALESCE(target_mapping.entity_settings -> 'variables', '[]'::jsonb)::text AS application_variables_json,
       COALESCE(current_history.chat_history, '[]'::jsonb)::text AS chat_history_json,
       COALESCE(current_history.chat_history_refs, '[]'::jsonb)::text AS chat_history_refs_json,
       -- ADR-0050 decision 9b: "share history from: now" on this
       -- participant (`since_joined`), else '' (the version decides).
       COALESCE(target_mapping.entity_settings ->> 'context_history', '')::text AS participant_context_history,
       -- #1902: when the reader joined, as after_joined reads it. Part of
       -- the view's binding: an agent re-added later sees less under
       -- since_joined, and its durable session must be re-seeded. The
       -- column is a zoneless timestamp; to_char fixes its text against the
       -- connection's DateStyle, so every replica hashes the same binding.
       to_char(target_mapping.created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US') AS participant_joined_at,
       COALESCE(conversation.meta -> 'internal_tools', '[]'::jsonb)::text AS internal_tools_json,
       -- #3535: the conversation's toolkit/MCP participants as tool entries
       -- (participant_tools below); the start path adds them to the agent's
       -- own tools. '[]' with none.
       COALESCE(participant_tools.tools, '[]'::jsonb)::text AS participant_tools_json,
       -- #3580: the model a person picked for this agent in this conversation
       -- (entity_settings.llm_settings), '{}' with none. The start path
       -- applies it only to a PUBLISHED version of a catalogue agent, the one
       -- case the participant-settings route lets a person store it.
       (CASE
           WHEN jsonb_typeof(target_mapping.entity_settings -> 'llm_settings') = 'object'
           THEN target_mapping.entity_settings -> 'llm_settings'
           ELSE '{}'::jsonb
       END)::text AS participant_llm_settings_json,
       -- BEGIN shared application_version_details_json projection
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
           'meta', COALESCE(NULLIF(application_version.meta::jsonb, 'null'::jsonb), '{}'::jsonb)
               -- ADR-0073: the toolkits of the version kept ready, by name, in the order of its
               -- links; what a nested agent keeps ready is read from its own version here.
               || COALESCE((
                   SELECT jsonb_build_object('keep_ready_toolkits', jsonb_agg(kept_tool.name ORDER BY kept_mapping.id))
                   FROM entity_tool_mapping AS kept_mapping
                   JOIN elitea_tools AS kept_tool ON kept_tool.id = kept_mapping.tool_id
                   WHERE kept_mapping.entity_version_id = application_version.id
                     AND kept_mapping.entity_type = 'agent'
                     AND kept_mapping.keep_ready
                     AND kept_tool.type <> 'application'
                   HAVING count(*) > 0
               ), '{}'::jsonb),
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
                                   WHEN tool.settings ->> 'application_version_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                                   THEN (tool.settings ->> 'application_version_id')::uuid
                                   ELSE NULL
                               END
                                 AND child_application_version.application_id = CASE
                                   WHEN tool.settings ->> 'application_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                                   THEN (tool.settings ->> 'application_id')::uuid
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
                    WHEN tool.settings ->> 'application_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                    THEN (tool.settings ->> 'application_id')::uuid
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
       -- END shared application_version_details_json projection
FROM chat_conversations AS conversation
JOIN chat_participant_mapping AS author_mapping
  ON author_mapping.conversation_id = conversation.id
JOIN chat_participants AS author_participant
  ON author_participant.id = author_mapping.participant_id
 AND author_participant.entity_name = 'user'
 AND author_participant.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
JOIN chat_participant_mapping AS target_mapping
  ON target_mapping.conversation_id = conversation.id
 AND target_mapping.participant_id = sqlc.arg(target_participant_id)::uuid
JOIN chat_participants AS target_participant
  ON target_participant.id = target_mapping.participant_id
 AND target_participant.entity_name = 'application'
-- A LEFT JOIN, and the WHERE below is what keeps it an inner one for every
-- turn addressed at an agent in the conversation's OWN project.
--
-- `application_versions` is a per-project table: this query runs inside the
-- conversation's tenant schema, so it can only ever see that project's rows.
-- A participant that names the catalogue twin of a PUBLISHED agent therefore
-- has no row to join here at all, and an inner join answered no rows -- the
-- 422 a conversation in project A got when it addressed an agent published in
-- the catalogue, which the legacy runtime allowed. The version for that one case is read
-- afterwards, from the catalogue project's own schema
-- (CurrentAgentStartRepository.resolveCatalogueApplicationVersion), so this
-- join is allowed to miss and the projection below is then a document of
-- nulls that the Go side REPLACES rather than reads.
--
-- Nothing else may miss it: the WHERE demands `application_version.id IS NOT
-- NULL` for the same-project case, which restores the inner join's exact
-- refusal, and admits the missing row ONLY for a participant whose project is
-- the catalogue project and is not the conversation's own.
LEFT JOIN application_versions AS application_version
  ON application_version.id = (target_mapping.entity_settings ->> 'version_id')::uuid
 AND application_version.application_id = (target_participant.entity_meta ->> 'id')::uuid
-- Chat history for this turn: one entry per prior message group, whose
-- `content` is the group's items flattened into ONE LangChain content array.
--
-- #606 part 3 added `attachment_message` to the items considered. Before it,
-- this LATERAL joined `text_message` alone, so a file attached in an EARLIER
-- turn was invisible to the model even though its row existed: the transcript
-- rendered it, the prompt did not mention it, and a follow-up question about
-- that file had nothing to answer from.
--
-- The rule is the legacy runtime's, not an invention: chat_history.py:67-73
-- EXTENDS an attachment item's stored `content` LIST into the group's content
-- array, in item order, alongside the text chunks -- it does not nest it, and
-- does not append one object per file. That is why the per-item CROSS JOIN
-- LATERAL emits chunk ROWS rather than a per-item array: `jsonb_agg` over the
-- rows is the flattening, and one ORDER BY (order_index, id, chunk_index) then
-- orders items and, within an item, its chunks -- the pre-#606 ordering
-- unchanged for a group that has only text.
--
-- WHY THE JOINS BECAME LEFT JOINS AND THE FILTER BECAME A WHERE. The old
-- `FILTER (WHERE message_text.content <> '')` cannot survive: it tests a
-- column that is NULL for an attachment item, so it would drop every
-- attachment chunk. The empty-text exclusion moves into the text branch's own
-- WHERE (`COALESCE(message_text.content, '') <> ''`, which also preserves the
-- inner join's old refusal of a text item with no payload row), and an item
-- that contributes no chunk simply produces no row. A group left with no
-- chunks at all disappears from the subquery exactly as it used to when the
-- FILTER made its `content` NULL, so the outer
-- `jsonb_array_length(...) > 0` gate keeps behaving identically -- while an
-- ATTACHMENT-ONLY group (no text item, which the pre-#606 shape could not
-- represent at all) now survives it.
--
-- `content` IS `json`, NOT `jsonb` (migrations/tenant/0127 records why), and
-- it is nullable with a legacy-era default of `'{}'::json` -- an OBJECT, not an
-- array. chat_history.py:70-74 carries a non-list fallback for exactly that
-- data. Here the CASE demands `jsonb_typeof(...) = 'array'` before expanding,
-- because `jsonb_array_elements` on a non-array raises 22023 and would fail
-- the whole resolve; a NULL or `{}` content contributes nothing instead of
-- injecting a chunk the model would have to read. The chunks are NOT
-- validated beyond that: their shape is the worker's and the model's
-- contract, and silently reshaping stored content here would make the
-- projection disagree with what the transcript renders.
LEFT JOIN LATERAL (
    SELECT jsonb_agg(
               jsonb_build_object(
                   'role', history_group.role,
                   'content', history_group.content,
                   'additional_kwargs', history_group.additional_kwargs
               )
               ORDER BY history_group.created_at, history_group.seq
           ) AS chat_history,
           -- ADR-0050 decision 9c (issue 1603): one reference per entry, in
           -- the same order. The worker appends to the reader's durable
           -- session, once, every entry it has not seen that is not the
           -- reader's own (its answers, and the messages sent to it, which
           -- its own turns already hold).
           jsonb_agg(
               jsonb_build_object(
                   'message_id', history_group.id,
                   'readers_own', history_group.readers_own,
                   -- ADR-0050 decision 9 (issue 1609): what Main needs to
                   -- build the reader's view from this projection. The
                   -- eligibility mode lives on the agent version (a
                   -- catalogue version is read after this query), so Main
                   -- applies it; these flags are the facts it reads.
                   'own_agent', history_group.own_agent,
                   'addressed', history_group.addressed,
                   'side', history_group.side,
                   'after_joined', history_group.after_joined,
                   'answered_by_reader', history_group.answered_by_reader
               )
               ORDER BY history_group.created_at, history_group.seq
           ) AS chat_history_refs
    FROM (
        SELECT message_group.id,
               message_group.created_at,
               message_group.seq,
               -- The reader's durable session belongs to the asking person
               -- (its user id is the principal's): only that person's own
               -- turns with the reader are in it. A turn of the same agent
               -- with another person is not.
               ((message_group.sent_to_id = target_participant.id
                 AND author.id = author_participant.id)
                OR (author.id = target_participant.id
                    AND EXISTS (
                        SELECT 1
                        FROM chat_message_group AS own_question
                        WHERE own_question.id = message_group.reply_to_id
                          AND own_question.author_participant_id = author_participant.id
                    ))) AS readers_own,
               -- BEGIN shared reader view facts
               -- The reader wrote it.
               (author.id = target_participant.id) AS own_agent,
               -- It is addressed to the reader (addressed_to, which the
               -- tenant/0162 trigger fills from sent_to_id).
               (target_participant.id = ANY(message_group.addressed_to)) AS addressed,
               -- Agent-to-agent side talk (ADR-0050 decision 7d).
               (message_group.visibility = 'side') AS side,
               -- Written after the reader joined the conversation.
               (message_group.created_at >= target_mapping.created_at) AS after_joined,
               -- The reader answered it, or a message to the reader replied
               -- to it: `addressed_only` keeps the message each one replied to.
               -- The ARRAY names no column of message_group, so it is one
               -- InitPlan read once per resolve, not a probe per history row.
               (message_group.id = ANY(ARRAY(
                   SELECT reader_reply.reply_to_id
                   FROM chat_message_group AS reader_reply
                   WHERE reader_reply.conversation_id = conversation.id
                     AND reader_reply.reply_to_id IS NOT NULL
                     AND (reader_reply.author_participant_id = target_participant.id
                          OR target_participant.id = ANY(reader_reply.addressed_to))
               ))) AS answered_by_reader,
               -- END shared reader view facts
               -- ADR-0050 decision 9a (issue 1603): only the READER's own
               -- answers are `assistant`. Before this, every non-user author
               -- was an unnamed `assistant`, so in a conversation with several
               -- agents the reader took a peer's words for its own. A peer's
               -- message is user-role and carries its author in
               -- `additional_kwargs.elitea_author`; the worker frames it as a
               -- labelled, untrusted message. A person other than the one
               -- asking is labelled the same way (kind `person`). The asking
               -- person's own messages and the reader's own answers carry an
               -- empty `additional_kwargs`, as before, so a one-person,
               -- one-agent conversation projects byte for byte as it did.
               -- A participant with no name gets an empty one: the worker's
               -- envelope, shared with the desktop seed, names it `unknown`.
               -- ADR-0058 E1.18a (#2566): `record` (the message group) and
               -- `author_is_actor` (its sender is the ASKING user: the same
               -- participant test as the own-message branch) ride every named author, so the worker can
               -- copy them into the envelope header; never from the client.
               CASE
                   WHEN author.entity_name = 'user' THEN 'user'
                   WHEN author.id = target_participant.id THEN 'assistant'
                   ELSE 'user'
               END AS role,
               CASE
                   -- Sent to people, not asked of the reader: always named, even
                   -- when the asking person wrote it, and marked as such.
                   WHEN message_group.meta ->> 'people_only' = 'true'
                   THEN jsonb_build_object(
                       'elitea_author', jsonb_build_object(
                           'kind', 'person',
                           'name', COALESCE(
                               NULLIF(btrim(author.meta ->> 'user_name'), ''),
                               NULLIF(btrim(author.entity_meta ->> 'user_name'), ''),
                               ''
                           ),
                           'record', message_group.id::text,
                           'author_is_actor', COALESCE(author.id = author_participant.id, false)
                       ),
                       'elitea_addressed', 'people'
                   )
                   WHEN author.id = author_participant.id
                     OR author.id = target_participant.id
                   THEN '{}'::jsonb
                   WHEN author.entity_name = 'user'
                   THEN jsonb_build_object('elitea_author', jsonb_build_object(
                       'kind', 'person',
                       'name', COALESCE(
                           NULLIF(btrim(author.meta ->> 'user_name'), ''),
                           NULLIF(btrim(author.entity_meta ->> 'user_name'), ''),
                           ''
                       ),
                       'record', message_group.id::text,
                       'author_is_actor', COALESCE(author.id = author_participant.id, false)
                   ))
                   ELSE jsonb_build_object('elitea_author', jsonb_build_object(
                       'kind', 'agent',
                       'name', COALESCE(
                           NULLIF(btrim(author.meta ->> 'name'), ''),
                           NULLIF(btrim(author.entity_meta ->> 'name'), ''),
                           ''
                       ),
                       'record', message_group.id::text,
                       'author_is_actor', false
                   ))
               END AS additional_kwargs,
               jsonb_agg(
                   item_chunk.chunk
                   ORDER BY message_item.order_index, message_item.seq,
                            item_chunk.chunk_index
               ) AS content
        FROM chat_message_group AS message_group
        JOIN chat_participants AS author
          ON author.id = message_group.author_participant_id
        JOIN chat_message_items AS message_item
          ON message_item.message_group_id = message_group.id
         AND message_item.item_type IN ('text_message', 'attachment_message', 'canvas_message')
        LEFT JOIN chat_messages_text AS message_text
          ON message_text.id = message_item.id
        LEFT JOIN chat_messages_attachment AS message_attachment
          ON message_attachment.id = message_item.id
        -- A CANVAS contributes its NEWEST version, as the legacy history does
        -- (elitea_core/utils/chat_history.py:57-66, `message.latest_version`).
        -- Carving an answer into a canvas DELETES the text item it came from
        -- (ConversationsRepo.CreateCanvas), so without this branch the words
        -- the user is looking at would vanish from the model's view of the
        -- conversation. Newest = the read path's own order (readCanvas:
        -- created_at DESC, id DESC).
        LEFT JOIN LATERAL (
            SELECT canvas_version.canvas_content, canvas_version.code_language,
                   octet_length(canvas_version.canvas_content) AS content_bytes
            FROM chat_canvas_versions AS canvas_version
            WHERE message_item.item_type = 'canvas_message'
              AND canvas_version.canvas_item_id = message_item.id
            ORDER BY canvas_version.created_at DESC, canvas_version.seq DESC
            LIMIT 1
        ) AS message_canvas ON TRUE
        LEFT JOIN chat_messages_canvas AS message_canvas_meta
          ON message_item.item_type = 'canvas_message'
         AND message_canvas_meta.id = message_item.id
        -- CANVAS TEXT IS BOUNDED, and the bound is EXPLICIT to the model.
        --
        -- The worker fetches this history under a 256 KiB ceiling (see the
        -- attachment bound below), and a canvas is user-editable text with no
        -- natural size: unbounded, one large document made every later turn
        -- of its conversation fail — unrecoverably, because history only
        -- grows. Writes are capped at 64 KiB per canvas
        -- (conversations.MaxCanvasContentBytes), and here the NEWEST canvases
        -- are carried in full while their combined size stays within a 64 KiB
        -- budget (65536 below; the same constant). Worst case, 128 KiB of
        -- attachment text plus 64 KiB of canvas text, which leaves a quarter
        -- of the worker's ceiling to the conversation's own words and the
        -- JSON framing.
        --
        -- A canvas past the budget is NOT silently dropped (the owner rejected
        -- silent truncation): it is replaced by a marker naming the canvas and
        -- its size, so the model knows the document exists and was withheld,
        -- and can say so rather than answer as if it had never been written.
        --
        -- `canvas_budget.bytes` is the size of this canvas plus every canvas
        -- positioned after it in the conversation (newest-first prefix sum,
        -- the attachment bound's own ordering). Counting a canvas after the
        -- current question too only ever withholds more, never less.
        LEFT JOIN LATERAL (
            SELECT COALESCE(sum(octet_length(newer_version.canvas_content)), 0) AS bytes
            FROM chat_message_items AS newer_item
            JOIN chat_message_group AS newer_group
              ON newer_group.id = newer_item.message_group_id
            CROSS JOIN LATERAL (
                SELECT newest.canvas_content
                FROM chat_canvas_versions AS newest
                WHERE newest.canvas_item_id = newer_item.id
                ORDER BY newest.created_at DESC, newest.seq DESC
                LIMIT 1
            ) AS newer_version
            WHERE message_item.item_type = 'canvas_message'
              AND newer_group.conversation_id = conversation.id
              AND newer_item.item_type = 'canvas_message'
              AND (newer_group.created_at, newer_group.seq, newer_item.order_index, newer_item.seq)
                >= (message_group.created_at, message_group.seq, message_item.order_index, message_item.seq)
        ) AS canvas_budget ON TRUE
        -- THE FENCE IS ONE BACKTICK LONGER than the longest backtick run in
        -- the content (and never shorter than the legacy three), so a canvas
        -- that itself holds a fenced block cannot close the fence early and
        -- spill the rest of the document out of it.
        LEFT JOIN LATERAL (
            SELECT repeat(chr(96), GREATEST(3, COALESCE(max(length(backtick_run.run[1])), 0) + 1)) AS marks
            FROM regexp_matches(message_canvas.canvas_content, chr(96) || '+', 'g') AS backtick_run(run)
        ) AS canvas_fence ON TRUE
        CROSS JOIN LATERAL (
            SELECT jsonb_build_object(
                       'type', 'text',
                       'text', '[Sent to people only: this message is for the people it @mentions and was not addressed to you.]'
                   ) AS chunk,
                   -1 AS chunk_index
            WHERE message_item.item_type = 'text_message'
              AND message_item.order_index = 0
              AND message_group.meta ->> 'people_only' = 'true'
              AND COALESCE(message_text.content, '') <> ''
            UNION ALL
            SELECT jsonb_build_object(
                       'type', 'text', 'text', message_text.content
                   ) AS chunk,
                   0 AS chunk_index
            WHERE message_item.item_type = 'text_message'
              AND COALESCE(message_text.content, '') <> ''
            UNION ALL
            -- The legacy rendering: a canvas with a language is fenced as
            -- ```<lang>\n\n<content>\n\n``` (a longer fence when the content
            -- holds backticks, see canvas_fence) and one without is its
            -- content. A canvas past the history budget is a marker instead
            -- (see canvas_budget). The one deviation is `document` (#879, a type
            -- the legacy runtime never had): its content IS the prose of the answer in Markdown,
            -- so it goes in as that prose rather than as a code block of a
            -- language no model knows. chr(96) is the backtick, spelled that
            -- way because sqlc embeds this text in a Go raw string.
            SELECT jsonb_build_object(
                       'type', 'text',
                       'text', CASE
                           WHEN canvas_budget.bytes > 65536
                           THEN '[Canvas "' || COALESCE(NULLIF(message_canvas_meta.name, ''), 'Untitled')
                                || '" (' || message_canvas.content_bytes::text
                                || ' bytes) is not included in this history: the conversation''s canvases exceed the '
                                || '65536-byte budget for canvas text, and only the newest canvases that fit are shown. '
                                || 'The user can still see and edit it in the conversation.]'
                           WHEN COALESCE(message_canvas.code_language, '') IN ('', 'document')
                           THEN message_canvas.canvas_content
                           ELSE canvas_fence.marks || message_canvas.code_language || chr(10) || chr(10)
                                || message_canvas.canvas_content || chr(10) || chr(10) || canvas_fence.marks
                       END
                   ) AS chunk,
                   0 AS chunk_index
            WHERE message_item.item_type = 'canvas_message'
              AND COALESCE(message_canvas.canvas_content, '') <> ''
            UNION ALL
            -- ADR-0058 E1.18a (#2566): an attachment's header marker gets
            -- the attachment's source record (its message group) and
            -- whether its sender is the ASKING user, computed here per run
            -- from the participant rows, never stored: the same file read in
            -- another user's run is not that user's own.
            SELECT CASE
                       WHEN jsonb_typeof(attachment_chunk.value -> 'elitea_attachment') = 'object'
                       THEN jsonb_set(
                           attachment_chunk.value, '{elitea_attachment}',
                           (attachment_chunk.value -> 'elitea_attachment') || jsonb_build_object(
                               'record', message_group.id::text,
                               'author_is_actor', COALESCE(author.id = author_participant.id, false)
                           )
                       )
                       ELSE attachment_chunk.value
                   END,
                   attachment_chunk.ordinality::integer
            FROM jsonb_array_elements(
                     CASE
                         WHEN message_item.item_type = 'attachment_message'
                          AND jsonb_typeof(
                                  COALESCE(message_attachment.content::jsonb, 'null'::jsonb)
                              ) = 'array'
                          -- ONLY THE FOUR NEWEST ATTACHMENTS CONTRIBUTE THEIR
                          -- CONTENT, and this bound is load-bearing rather than
                          -- tasteful.
                          --
                          -- #607 stores up to 32 KiB of extracted text per
                          -- attachment. This projection feeds chat_history,
                          -- chat_history is the agent input bundle, and the
                          -- WORKER fetches that bundle under a 256 KiB ceiling
                          -- (content_max_body_bytes -> _V1_INPUT_CONTENT_BYTES,
                          -- serve.py:982; it raises above it,
                          -- transport/input_content.py:169,250,260). elitea-main
                          -- allows 1 MiB (MaxAgentExecutionInputBytes), so
                          -- nothing on this side would have refused the frame
                          -- first. Unbounded, a user who attached ~8 documents
                          -- over a session pushed the bundle past 256 KiB and
                          -- then EVERY further turn in that conversation failed
                          -- — unrecoverably, because history only grows, so the
                          -- conversation had to be abandoned.
                          --
                          -- Four newest x 32 KiB = 128 KiB worst case, half the
                          -- worker's ceiling, leaving the rest to the text of
                          -- the conversation itself.
                          --
                          -- NEWEST rather than oldest: a follow-up question is
                          -- about the file just attached. An older attachment
                          -- still appears in the transcript and still carries
                          -- its header chunk here (only the CONTENT is
                          -- withheld), so the model is told the file exists and
                          -- that read tools are available — the pre-#607
                          -- behaviour, which is the right thing to degrade to.
                          AND (
                              SELECT count(*)
                              FROM chat_message_items AS newer_item
                              JOIN chat_message_group AS newer_group
                                ON newer_group.id = newer_item.message_group_id
                              WHERE newer_group.conversation_id = conversation.id
                                AND newer_item.item_type = 'attachment_message'
                                AND (newer_group.created_at, newer_group.seq, newer_item.order_index, newer_item.seq)
                                  > (message_group.created_at, message_group.seq, message_item.order_index, message_item.seq)
                          ) < 4
                         THEN message_attachment.content::jsonb
                         ELSE '[]'::jsonb
                     END
                 ) WITH ORDINALITY AS attachment_chunk(value, ordinality)
            -- AN EMBEDDED IMAGE IS NOT CARRIED FORWARD.
            --
            -- #979 appends an `image_url` chunk carrying the picture's base64
            -- bytes to the attachment's stored `content`. That chunk belongs
            -- to the turn it was attached on — admission splices it into
            -- `input_attachments` from memory (currentTurnInputAttachments)
            -- and never reads it back from here.
            --
            -- Letting it ride this projection put a data URL into EVERY later
            -- turn of the conversation. The bound above withholds a fourth
            -- older attachment's text, which is 32 KiB; an image is up to a
            -- third again of its raw cap once base64'd, so four of them alone
            -- exceed the worker's whole 256 KiB fetch ceiling and the
            -- conversation becomes unrecoverable — history only grows. It is
            -- also the one chunk type whose omission costs nothing the model
            -- can act on: the file's HEADER chunk still says a picture was
            -- attached, names it, and says a file-reading tool can open it.
            WHERE attachment_chunk.value ->> 'type' IS DISTINCT FROM 'image_url'
        ) AS item_chunk
        WHERE message_group.conversation_id = conversation.id
          AND message_group.created_at < COALESCE(
              (
                  SELECT current_question.created_at
                  FROM chat_message_group AS current_question
                  WHERE current_question.conversation_id = conversation.id
                    AND current_question.id = sqlc.arg(question_id)::uuid
              ),
              statement_timestamp() AT TIME ZONE 'UTC'
          )
          -- A failed response has no usable assistant content, but its user
          -- request used to survive this projection. A later regeneration
          -- then rebuilt the session with an unanswered prior instruction and
          -- the model resumed that instruction instead of the selected turn.
          -- Keep history as completed pairs: assistant groups must be final
          -- successes, and a user group must have at least one such reply with
          -- content that this projection can carry.
          AND (
              (
                  author.entity_name <> 'user'
                  AND NOT message_group.is_streaming
                  AND COALESCE(message_group.meta ->> 'is_error', 'false') = 'false'
              )
              OR (
                  author.entity_name = 'user'
                  AND EXISTS (
                      SELECT 1
                      FROM chat_message_group AS completed_reply
                      JOIN chat_participants AS completed_reply_author
                        ON completed_reply_author.id = completed_reply.author_participant_id
                       AND completed_reply_author.entity_name <> 'user'
                      -- A reply is "completed" when it holds words the model
                      -- will be shown: a non-empty text item, or a canvas whose
                      -- newest version is non-empty. "Open as document" carves
                      -- the WHOLE answer into one canvas and leaves no text
                      -- item at all; testing text alone dropped the question
                      -- that answer replied to from every later turn.
                      JOIN chat_message_items AS completed_reply_item
                        ON completed_reply_item.message_group_id = completed_reply.id
                       AND (
                           (
                               completed_reply_item.item_type = 'text_message'
                               AND EXISTS (
                                   SELECT 1
                                   FROM chat_messages_text AS completed_reply_text
                                   WHERE completed_reply_text.id = completed_reply_item.id
                                     AND COALESCE(completed_reply_text.content, '') <> ''
                               )
                           )
                           OR (
                               completed_reply_item.item_type = 'canvas_message'
                               AND COALESCE((
                                   SELECT completed_reply_canvas.canvas_content
                                   FROM chat_canvas_versions AS completed_reply_canvas
                                   WHERE completed_reply_canvas.canvas_item_id = completed_reply_item.id
                                   ORDER BY completed_reply_canvas.created_at DESC, completed_reply_canvas.seq DESC
                                   LIMIT 1
                               ), '') <> ''
                           )
                       )
                      WHERE completed_reply.conversation_id = conversation.id
                        AND completed_reply.reply_to_id = message_group.id
                        AND NOT completed_reply.is_streaming
                        AND COALESCE(completed_reply.meta ->> 'is_error', 'false') = 'false'
                        AND completed_reply.created_at < COALESCE(
                            (
                                SELECT current_question.created_at
                                FROM chat_message_group AS current_question
                                WHERE current_question.conversation_id = conversation.id
                                  AND current_question.id = sqlc.arg(question_id)::uuid
                            ),
                            statement_timestamp() AT TIME ZONE 'UTC'
                        )
                  )
              )
              -- A message the person wrote to PEOPLE (a people-only post,
              -- PostHumanMessage) never gets a reply, so the pair rule above
              -- would drop it from every later turn. It is a visible message
              -- like any other person's (ADR-0050 decision 9a), identified by
              -- the marker its writer sets, NOT by "a user group with no
              -- reply": that would bring back the question of a failed or
              -- aborted turn.
              OR (
                  author.entity_name = 'user'
                  AND message_group.reply_to_id IS NULL
                  AND message_group.meta ->> 'people_only' = 'true'
              )
          )
        GROUP BY message_group.id, message_group.created_at, message_group.seq,
                 message_group.sent_to_id, message_group.reply_to_id, author.id,
                 message_group.addressed_to, message_group.visibility
    ) AS history_group
    WHERE jsonb_array_length(history_group.content) > 0
) AS current_history ON TRUE
-- #3535: the conversation's toolkit (and MCP) participants, in the SAME tool
-- shape ResolveCurrentAdhocTurn gives a model chat. The start path appends
-- them to the agent's own tools (deduplicated by toolkit id), and the freeze
-- then resolves, guardrail-filters and connector-gates them exactly like the
-- agent's own toolkits. Every toolkit participant must be a toolkit row of
-- the conversation's project: the invalid-toolkit clause below refuses the
-- turn otherwise (toolkit_invalid), so none is dropped silently.
LEFT JOIN LATERAL (
    SELECT jsonb_agg(
               jsonb_build_object(
                   'id', participant_tool.id,
                   'type', participant_tool.type,
                   'name', participant_tool.name,
                   'description', participant_tool.description,
                   'author_id', participant_tool.author_id,
                   'project_id', sqlc.arg(project_id)::uuid,
                   'settings', participant_tool.settings,
                   'meta', participant_tool.meta,
                   'created_at', participant_tool.created_at,
                   'toolkit_name', participant_tool.name,
                   'author', NULL,
                   'agent_type', NULL,
                   'online', NULL,
                   'icon_meta', NULL,
                   'variables', '[]'::jsonb,
                   'is_pinned', FALSE,
                   'indexes_count', NULL
               )
               ORDER BY participant_toolkit_mapping.id
           ) AS tools
    FROM chat_participant_mapping AS participant_toolkit_mapping
    JOIN chat_participants AS participant_toolkit
      ON participant_toolkit.id = participant_toolkit_mapping.participant_id
     AND participant_toolkit.entity_name = 'toolkit'
    JOIN elitea_tools AS participant_tool
      ON participant_tool.id::text = participant_toolkit.entity_meta ->> 'id'
    WHERE participant_toolkit_mapping.conversation_id = conversation.id
      AND participant_toolkit.entity_meta ->> 'project_id' = (sqlc.arg(project_id)::uuid)::text
      AND participant_tool.type <> 'application'
) AS participant_tools ON TRUE
WHERE conversation.id = sqlc.arg(conversation_id)
  -- THE TENANCY BOUNDARY, AND THE ONE HOLE IN IT.
  --
  -- First branch: the agent lives in the project the turn runs in. That is
  -- every ordinary turn, and `application_version.id IS NOT NULL` is what
  -- makes the LEFT JOIN above behave exactly like the inner join it replaced.
  --
  -- Second branch: the agent lives in the PUBLIC (catalogue) project and the
  -- turn does not. This is a published agent being chatted with from another
  -- project -- the catalogue's whole purpose -- and it is the only foreign
  -- project admitted. A private agent in somebody else's project still finds
  -- no branch and the turn is still refused, which is the boundary itself.
  --
  -- The branch does NOT decide that the version may be used: it only lets the
  -- row out of this query. Whether that version is actually `published`, and
  -- what it contains, is settled by the second read in the catalogue project's
  -- own schema. A DRAFT in the catalogue project is refused there.
  AND (
      (
          (target_participant.entity_meta ->> 'project_id')::uuid = sqlc.arg(project_id)::uuid
          AND application_version.id IS NOT NULL
      )
      OR (
          (target_participant.entity_meta ->> 'project_id')::uuid <> sqlc.arg(project_id)::uuid
          AND (target_participant.entity_meta ->> 'project_id')::uuid
              = sqlc.arg(catalogue_project_id)::uuid
      )
  )
  AND jsonb_typeof(COALESCE(conversation.meta -> 'internal_tools', '[]'::jsonb)) = 'array'
  AND NOT EXISTS (
      SELECT 1
      FROM jsonb_array_elements(
          CASE
              WHEN jsonb_typeof(COALESCE(conversation.meta -> 'internal_tools', '[]'::jsonb)) = 'array'
              THEN COALESCE(conversation.meta -> 'internal_tools', '[]'::jsonb)
              ELSE '[]'::jsonb
          END
      ) AS internal_tool(value)
      WHERE jsonb_typeof(internal_tool.value) <> 'string'
         OR internal_tool.value #>> '{}' NOT IN (
                 -- The platform's authorable internal-tool catalogue (the agent
                 -- form's own list plus ask_user). Admission means "the product
                 -- can do this": the Python worker serves the whole set and the
                 -- native runtime skips what it lacks with a logged
                 -- agent_internal_tool_skipped — so a form toggle can no longer
                 -- make the resolver return zero rows and every send answer 422.
                 'ask_user', 'attachments', 'data_analysis', 'image_generation',
                 'internal_mcp', 'lazy_tools_mode', 'planner', 'project_context_builder',
                 'pyodide', 'skills_builder', 'subagents', 'swarm', 'web_search'
             )
  )
  -- The version's own internal-tool list, admitted by the SAME rule as the
  -- conversation's list above rather than by a literal-array match.
  --
  -- The old rule was `IN ('[]', '["ask_user"]')`, and it refused two things it
  -- did not mean to. `internal_mcp` is one: the previous create-agent form
  -- seeded it into every new version, so every agent authored through the
  -- product's own UI resolved zero rows here and answered 422 on every send —
  -- while the conversation clause four lines up admits that exact name, and
  -- `currentRuntimeInternalTools` (internal/application/agentexecution/start.go)
  -- accepts it and drops it, because internal MCP reaches the worker through
  -- the frozen tools projection instead. A whole-array match also refused a
  -- list that merely repeated or reordered admitted names.
  --
  -- The freeze removes `internal_mcp` from the snapshot before the runtime sees
  -- it (normalizeCurrentAgentRuntimeProfile), so admitting it here does not
  -- claim a capability the runtime lacks: it lets an already-saved agent run.
  AND jsonb_typeof(COALESCE(application_version.meta::jsonb -> 'internal_tools', '[]'::jsonb)) = 'array'
  AND NOT EXISTS (
      SELECT 1
      FROM jsonb_array_elements(
          CASE
              WHEN jsonb_typeof(COALESCE(application_version.meta::jsonb -> 'internal_tools', '[]'::jsonb)) = 'array'
              THEN COALESCE(application_version.meta::jsonb -> 'internal_tools', '[]'::jsonb)
              ELSE '[]'::jsonb
          END
      ) AS version_internal_tool(value)
      WHERE jsonb_typeof(version_internal_tool.value) <> 'string'
         OR version_internal_tool.value #>> '{}' NOT IN (
                 -- The platform's authorable internal-tool catalogue (the agent
                 -- form's own list plus ask_user). Admission means "the product
                 -- can do this": the Python worker serves the whole set and the
                 -- native runtime skips what it lacks with a logged
                 -- agent_internal_tool_skipped — so a form toggle can no longer
                 -- make the resolver return zero rows and every send answer 422.
                 'ask_user', 'attachments', 'data_analysis', 'image_generation',
                 'internal_mcp', 'lazy_tools_mode', 'planner', 'project_context_builder',
                 'pyodide', 'skills_builder', 'subagents', 'swarm', 'web_search'
             )
  )
  AND COALESCE(
      conversation.meta #>> '{context_analytics,last_summarization,summary_content}',
      ''
  ) = ''
  -- #946: the project_context ADMISSION GATE that used to live here is gone.
  -- It read NOT EXISTS (SELECT 1 FROM configuration WHERE type = 'project_context'
  -- AND enabled AND content <> ''), so a project whose Settings > Project Context
  -- was enabled and non-empty resolved ZERO rows here and every send in it answered
  -- 422 unsupported_agent_execution — including the send that would have edited the
  -- context back off. It existed only because project-context INJECTION was
  -- unimplemented, and failing closed was preferred to running a turn that silently
  -- ignored the project's context. Injection now exists: the start path reads the
  -- row (internal/infra/db/repos.ProjectContextRepo) and splices its content onto
  -- the turn's instructions field — the same field memory recall rides
  -- (internal/application/agentexecution/projectcontext.go) — so the gate has
  -- nothing left to protect and is a refusal with no cause.
  --
  -- #3535: a toolkit participant used to refuse every agent and pipeline turn
  -- here (toolkit_participant). The turn now carries those toolkits
  -- (participant_tools above), so only a participant that names no toolkit of
  -- this project refuses, as it does for a model chat
  -- (ResolveCurrentAdhocTurn).
  --
  -- #4081: a toolkit of this project that was deleted after it joined does not
  -- refuse. It adds no tools (participant_tools joins the toolkit), and the
  -- conversation read marks the participant, so the chat names it.
  AND NOT EXISTS (
      SELECT 1
      FROM chat_participant_mapping AS invalid_toolkit_mapping
      JOIN chat_participants AS invalid_toolkit_participant
        ON invalid_toolkit_participant.id = invalid_toolkit_mapping.participant_id
       AND invalid_toolkit_participant.entity_name = 'toolkit'
      LEFT JOIN elitea_tools AS invalid_toolkit
        ON invalid_toolkit.id::text = invalid_toolkit_participant.entity_meta ->> 'id'
      WHERE invalid_toolkit_mapping.conversation_id = conversation.id
        AND (
            invalid_toolkit_participant.entity_meta ->> 'project_id'
                IS DISTINCT FROM (sqlc.arg(project_id)::uuid)::text
            OR COALESCE(invalid_toolkit_participant.entity_meta ->> 'id', '') !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
            OR invalid_toolkit.type = 'application'
        )
  )
  AND NOT EXISTS (
      SELECT 1
      FROM chat_message_group AS pending_response
      WHERE pending_response.conversation_id = conversation.id
        AND pending_response.is_streaming
        AND NOT EXISTS (
            SELECT 1
            FROM chat_message_group AS newer_response
            WHERE newer_response.conversation_id = pending_response.conversation_id
              AND newer_response.reply_to_id IS NOT NULL
              AND (
                  newer_response.created_at > pending_response.created_at
                  OR (
                      newer_response.created_at = pending_response.created_at
                      AND newer_response.seq > pending_response.seq
                  )
              )
        )
        AND NOT EXISTS (
            SELECT 1
            FROM chat_message_group AS retried_question
            WHERE retried_question.id = pending_response.reply_to_id
              AND retried_question.id = sqlc.arg(question_id)::uuid
        )
  )
  AND NOT EXISTS (
      SELECT 1
      FROM chat_message_group AS historical_group
      JOIN chat_message_items AS historical_item
        ON historical_item.message_group_id = historical_group.id
      WHERE historical_group.conversation_id = conversation.id
        AND historical_group.created_at < COALESCE(
            (
                SELECT current_question.created_at
                FROM chat_message_group AS current_question
                WHERE current_question.conversation_id = conversation.id
                  AND current_question.id = sqlc.arg(question_id)::uuid
            ),
            statement_timestamp() AT TIME ZONE 'UTC'
        )
        AND (
            -- #606: `attachment_message` is NOT here any more, and that
            -- removal is load-bearing rather than tidying.
            --
            -- This gate refuses a conversation whose history contains an item
            -- type this parity slice cannot serve. `attachment_message`
            -- belonged in it only because nothing in this service could
            -- produce one, so the type meant "a legacy-era conversation".
            -- Admission now WRITES those items, so leaving it here made the
            -- gate read its own output: the turn carrying the file was
            -- admitted and the NEXT turn on that conversation was refused.
            -- Attaching a file ended the conversation.
            --
            -- Allowing it is not a claim that the attachment reaches the
            -- model. It does not: input_attachments is still hardcoded empty
            -- (application/agentexecution/{start,adhoc}.go) and no document
            -- text is extracted. It is a claim that a follow-up turn is in
            -- EXACTLY the position it was in before #606 — proceeding without
            -- the file — which is strictly better than refusing it outright.
            --
            -- `canvas_message` is NOT here any more either: the history
            -- projection above serves a canvas's newest version to the
            -- model, so the turn answers the conversation on screen. Gating it
            -- made every canvas — "Open as document" included — end the
            -- conversation: the next send answered 422 "This agent turn
            -- requires the current execution path."
            --
            -- `context_message` stays: it changes what the model must be
            -- shown, and this projection does not render it, so serving a turn
            -- without it would answer a different conversation than the one
            -- on screen.
            historical_item.item_type = 'context_message'
        )
  );

-- name: ResolveCurrentApplicationNestingNode :one
SELECT application_version.id AS application_version_id,
       application_version.application_id,
       application_version.agent_type,
       COALESCE((
           SELECT jsonb_agg(
               jsonb_build_object(
                   'skill_id', skill_mapping.skill_id,
                   'name', skill.name,
                   'icon_meta', CASE
                       WHEN skill_version.id IS NULL THEN 'null'::jsonb
                       ELSE COALESCE(skill_version.meta -> 'icon_meta', 'null'::jsonb)
                   END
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
       ), '[]'::jsonb)::text AS skills_json,
       COALESCE((
           SELECT jsonb_agg(
               jsonb_build_object(
                   'tool_id', child_tool.id,
                   'tool_name', child_tool.name,
                   'application_id', child_tool.settings -> 'application_id',
                   'application_version_id', child_tool.settings -> 'application_version_id'
               )
               ORDER BY child_mapping.id
           )
           FROM entity_tool_mapping AS child_mapping
           JOIN elitea_tools AS child_tool
             ON child_tool.id = child_mapping.tool_id
           WHERE child_mapping.entity_version_id = application_version.id
             AND child_mapping.entity_type = 'agent'
             AND child_tool.type = 'application'
       ), '[]'::jsonb)::text AS child_applications_json
FROM application_versions AS application_version
WHERE application_version.id = sqlc.arg(application_version_id);

-- name: ResolveCurrentApplicationVersionDetails :one
SELECT application_version.id AS application_version_id,
       application_version.application_id,
       -- BEGIN shared application_version_details_json projection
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
           'meta', COALESCE(NULLIF(application_version.meta::jsonb, 'null'::jsonb), '{}'::jsonb)
               -- ADR-0073: the toolkits of the version kept ready, by name, in the order of its
               -- links; what a nested agent keeps ready is read from its own version here.
               || COALESCE((
                   SELECT jsonb_build_object('keep_ready_toolkits', jsonb_agg(kept_tool.name ORDER BY kept_mapping.id))
                   FROM entity_tool_mapping AS kept_mapping
                   JOIN elitea_tools AS kept_tool ON kept_tool.id = kept_mapping.tool_id
                   WHERE kept_mapping.entity_version_id = application_version.id
                     AND kept_mapping.entity_type = 'agent'
                     AND kept_mapping.keep_ready
                     AND kept_tool.type <> 'application'
                   HAVING count(*) > 0
               ), '{}'::jsonb),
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
                                   WHEN tool.settings ->> 'application_version_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                                   THEN (tool.settings ->> 'application_version_id')::uuid
                                   ELSE NULL
                               END
                                 AND child_application_version.application_id = CASE
                                   WHEN tool.settings ->> 'application_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                                   THEN (tool.settings ->> 'application_id')::uuid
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
                    WHEN tool.settings ->> 'application_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                    THEN (tool.settings ->> 'application_id')::uuid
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
       -- END shared application_version_details_json projection
-- The projection above is ResolveCurrentApplicationTurn's
-- `application_version_details_json` block, copied verbatim rather than shared.
-- Both copies sit between the `-- BEGIN/END shared
-- application_version_details_json projection` markers, and
-- TestSharedApplicationVersionDetailsProjectionsAreIdentical
-- (internal/db/sqlcgen/agent_chat_shared_projection_test.go) extracts both and
-- fails the build if a single byte between the markers diverges. Keep the
-- markers on their own lines and edit the two blocks together.
-- Both documents are read by the SAME decoder in the native
-- runtime (`OrdinaryNoToolProfile::from_nested_version` and
-- `FrozenToolSnapshot::from_version_details`,
-- services/elitea-worker-rust/src/agents/assembly.rs) and frozen by the SAME
-- freeze (`FreezeCurrentApplicationVersion`,
-- internal/application/agentexecution/tools.go), so a parent's definition and a
-- nested child's must have one shape. What is deliberately absent is everything
-- the turn projection derives from a conversation — chat history, participants,
-- the conversation's own internal-tool list — because a nested child has no
-- conversation: it is invoked as a tool inside the parent's turn.
--
-- BOTH identity arguments are filters, and that is load-bearing rather than
-- defensive. The worker names the pair in its request path
-- (`/runtime-context/applications/{application_id}/versions/{version_id}`,
-- services/elitea-worker-rust/src/transport/runtime_context.rs:448-469) and
-- validates the pair it gets back (:554-564). Keying on the version alone would
-- let a stored reference whose `application_id` disagrees with its
-- `application_version_id` still resolve a definition — the exact mismatch
-- `materializeCurrentApplicationToolNestedSkills` refuses on the start path
-- (internal/infra/db/repos/agent_nesting.go).
FROM application_versions AS application_version
WHERE application_version.id = sqlc.arg(application_version_id)
  AND application_version.application_id = sqlc.arg(application_id);

-- name: ResolveCurrentAdhocTurn :one
SELECT conversation.id AS conversation_id,
       author_participant.id AS author_participant_id,
       target_participant.id AS target_participant_id,
       COALESCE(target_mapping.entity_settings -> 'llm_settings', '{}'::jsonb)::text AS llm_settings_json,
       (CASE
           WHEN COALESCE(conversation.meta ->> 'default_instructions', '') = ''
           THEN COALESCE(conversation.instructions, '')
           WHEN COALESCE(conversation.instructions, '') = ''
           THEN conversation.meta ->> 'default_instructions'
           ELSE conversation.instructions || E'\n\n' || (conversation.meta ->> 'default_instructions')
       END)::text AS instructions,
       COALESCE(conversation.meta, '{}'::jsonb)::text AS conversation_meta_json,
       COALESCE(current_tools.tools, '[]'::jsonb)::text AS tools_json,
       COALESCE(current_history.chat_history, '[]'::jsonb)::text AS chat_history_json,
       COALESCE(current_history.chat_history_refs, '[]'::jsonb)::text AS chat_history_refs_json,
       -- #1902: when the reader joined (see ResolveCurrentApplicationTurn).
       to_char(target_mapping.created_at, 'YYYY-MM-DD"T"HH24:MI:SS.US') AS participant_joined_at
FROM chat_conversations AS conversation
JOIN chat_participant_mapping AS author_mapping
  ON author_mapping.conversation_id = conversation.id
JOIN chat_participants AS author_participant
  ON author_participant.id = author_mapping.participant_id
 AND author_participant.entity_name = 'user'
 AND author_participant.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
JOIN chat_participant_mapping AS target_mapping
  ON target_mapping.conversation_id = conversation.id
JOIN chat_participants AS target_participant
  ON target_participant.id = target_mapping.participant_id
 AND target_participant.entity_name = 'dummy'
 AND (
     sqlc.arg(target_participant_id)::uuid = '00000000-0000-0000-0000-000000000000'::uuid
     OR target_participant.id = sqlc.arg(target_participant_id)::uuid
 )
LEFT JOIN LATERAL (
    SELECT jsonb_agg(current_tool.payload ORDER BY current_tool.mapping_id) AS tools
    FROM (
        SELECT toolkit_mapping.id AS mapping_id,
               jsonb_build_object(
                   'id', tool.id,
                   'type', tool.type,
                   'name', tool.name,
                   'description', tool.description,
                   'author_id', tool.author_id,
                   'project_id', sqlc.arg(project_id)::uuid,
                   'settings', tool.settings,
                   'meta', tool.meta,
                   'created_at', tool.created_at,
                   'toolkit_name', tool.name,
                   'author', NULL,
                   'agent_type', NULL,
                   'online', NULL,
                   'icon_meta', NULL,
                   'variables', '[]'::jsonb,
                   'is_pinned', FALSE,
                   'indexes_count', NULL
               ) AS payload
        FROM chat_participant_mapping AS toolkit_mapping
        JOIN chat_participants AS toolkit_participant
          ON toolkit_participant.id = toolkit_mapping.participant_id
         AND toolkit_participant.entity_name = 'toolkit'
        JOIN elitea_tools AS tool
          ON tool.id::text = toolkit_participant.entity_meta ->> 'id'
        WHERE toolkit_mapping.conversation_id = conversation.id
          AND toolkit_participant.entity_meta ->> 'project_id' = (sqlc.arg(project_id)::uuid)::text

        UNION ALL

        SELECT application_mapping.id AS mapping_id,
               jsonb_build_object(
                   'type', 'application',
                   'name', application_participant.meta ->> 'name',
                   'description', COALESCE(application_participant.meta ->> 'description', ''),
                   'author_id', sqlc.arg(actor_user_id)::uuid,
                   'participant_id', application_participant.id,
                   'project_id', sqlc.arg(project_id)::uuid,
                   'settings', jsonb_build_object(
                       'variables', '[]'::jsonb,
                       'application_id', application_version.application_id,
                       'selected_tools', '[]'::jsonb,
                       'application_version_id', application_version.id
                   ),
                   'id', NULL,
                   'toolkit_name', application_participant.meta ->> 'name',
                   'agent_type', COALESCE(
                       application_participant.meta ->> 'agent_type',
                       application_version.agent_type
                   ),
                   'created_at', statement_timestamp()
               ) AS payload
        FROM chat_participant_mapping AS application_mapping
        JOIN chat_participants AS application_participant
          ON application_participant.id = application_mapping.participant_id
         AND application_participant.entity_name = 'application'
        JOIN application_versions AS application_version
          ON application_version.application_id::text = application_participant.entity_meta ->> 'id'
         AND application_version.id::text = application_mapping.entity_settings ->> 'version_id'
        WHERE application_mapping.conversation_id = conversation.id
          AND application_participant.entity_meta ->> 'project_id'
              = (sqlc.arg(project_id)::uuid)::text
          AND COALESCE(application_participant.meta ->> 'name', '') <> ''
          -- Admitted by the same rule as the conversation's own list: `internal_mcp`
          -- is dropped from the snapshot by the freeze
          -- (normalizeCurrentAgentRuntimeProfile), not refused here, or every agent the
          -- previous create form seeded it into stops answering. See the fuller note on
          -- ResolveCurrentApplicationTurn's copy of this clause.
          AND jsonb_typeof(COALESCE(application_version.meta -> 'internal_tools', '[]'::jsonb)) = 'array'
          AND NOT EXISTS (
              SELECT 1
              FROM jsonb_array_elements(
                  CASE
                      WHEN jsonb_typeof(COALESCE(application_version.meta -> 'internal_tools', '[]'::jsonb)) = 'array'
                      THEN COALESCE(application_version.meta -> 'internal_tools', '[]'::jsonb)
                      ELSE '[]'::jsonb
                  END
              ) AS nested_internal_tool(value)
              WHERE jsonb_typeof(nested_internal_tool.value) <> 'string'
                 OR nested_internal_tool.value #>> '{}' NOT IN (
                 -- The platform's authorable internal-tool catalogue (the agent
                 -- form's own list plus ask_user). Admission means "the product
                 -- can do this": the Python worker serves the whole set and the
                 -- native runtime skips what it lacks with a logged
                 -- agent_internal_tool_skipped — so a form toggle can no longer
                 -- make the resolver return zero rows and every send answer 422.
                 'ask_user', 'attachments', 'data_analysis', 'image_generation',
                 'internal_mcp', 'lazy_tools_mode', 'planner', 'project_context_builder',
                 'pyodide', 'skills_builder', 'subagents', 'swarm', 'web_search'
             )
          )
    ) AS current_tool
) AS current_tools ON TRUE
-- Chat history for this turn: one entry per prior message group, whose
-- `content` is the group's items flattened into ONE LangChain content array.
--
-- #606 part 3 added `attachment_message` to the items considered. Before it,
-- this LATERAL joined `text_message` alone, so a file attached in an EARLIER
-- turn was invisible to the model even though its row existed: the transcript
-- rendered it, the prompt did not mention it, and a follow-up question about
-- that file had nothing to answer from.
--
-- The rule is the legacy runtime's, not an invention: chat_history.py:67-73
-- EXTENDS an attachment item's stored `content` LIST into the group's content
-- array, in item order, alongside the text chunks -- it does not nest it, and
-- does not append one object per file. That is why the per-item CROSS JOIN
-- LATERAL emits chunk ROWS rather than a per-item array: `jsonb_agg` over the
-- rows is the flattening, and one ORDER BY (order_index, id, chunk_index) then
-- orders items and, within an item, its chunks -- the pre-#606 ordering
-- unchanged for a group that has only text.
--
-- WHY THE JOINS BECAME LEFT JOINS AND THE FILTER BECAME A WHERE. The old
-- `FILTER (WHERE message_text.content <> '')` cannot survive: it tests a
-- column that is NULL for an attachment item, so it would drop every
-- attachment chunk. The empty-text exclusion moves into the text branch's own
-- WHERE (`COALESCE(message_text.content, '') <> ''`, which also preserves the
-- inner join's old refusal of a text item with no payload row), and an item
-- that contributes no chunk simply produces no row. A group left with no
-- chunks at all disappears from the subquery exactly as it used to when the
-- FILTER made its `content` NULL, so the outer
-- `jsonb_array_length(...) > 0` gate keeps behaving identically -- while an
-- ATTACHMENT-ONLY group (no text item, which the pre-#606 shape could not
-- represent at all) now survives it.
--
-- `content` IS `json`, NOT `jsonb` (migrations/tenant/0127 records why), and
-- it is nullable with a legacy-era default of `'{}'::json` -- an OBJECT, not an
-- array. chat_history.py:70-74 carries a non-list fallback for exactly that
-- data. Here the CASE demands `jsonb_typeof(...) = 'array'` before expanding,
-- because `jsonb_array_elements` on a non-array raises 22023 and would fail
-- the whole resolve; a NULL or `{}` content contributes nothing instead of
-- injecting a chunk the model would have to read. The chunks are NOT
-- validated beyond that: their shape is the worker's and the model's
-- contract, and silently reshaping stored content here would make the
-- projection disagree with what the transcript renders.
LEFT JOIN LATERAL (
    SELECT jsonb_agg(
               jsonb_build_object(
                   'role', history_group.role,
                   'content', history_group.content,
                   'additional_kwargs', history_group.additional_kwargs
               )
               ORDER BY history_group.created_at, history_group.seq
           ) AS chat_history,
           -- ADR-0050 decision 9c (issue 1603): one reference per entry, in
           -- the same order. The worker appends to the reader's durable
           -- session, once, every entry it has not seen that is not the
           -- reader's own (its answers, and the messages sent to it, which
           -- its own turns already hold).
           jsonb_agg(
               jsonb_build_object(
                   'message_id', history_group.id,
                   'readers_own', history_group.readers_own,
                   -- ADR-0050 decision 9 (issue 1609): what Main needs to
                   -- build the reader's view from this projection. The
                   -- eligibility mode lives on the agent version (a
                   -- catalogue version is read after this query), so Main
                   -- applies it; these flags are the facts it reads.
                   'own_agent', history_group.own_agent,
                   'addressed', history_group.addressed,
                   'side', history_group.side,
                   'after_joined', history_group.after_joined,
                   'answered_by_reader', history_group.answered_by_reader
               )
               ORDER BY history_group.created_at, history_group.seq
           ) AS chat_history_refs
    FROM (
        SELECT message_group.id,
               message_group.created_at,
               message_group.seq,
               -- The reader's durable session belongs to the asking person
               -- (its user id is the principal's): only that person's own
               -- turns with the reader are in it. A turn of the same agent
               -- with another person is not.
               ((message_group.sent_to_id = target_participant.id
                 AND author.id = author_participant.id)
                OR (author.id = target_participant.id
                    AND EXISTS (
                        SELECT 1
                        FROM chat_message_group AS own_question
                        WHERE own_question.id = message_group.reply_to_id
                          AND own_question.author_participant_id = author_participant.id
                    ))) AS readers_own,
               -- BEGIN shared reader view facts
               -- The reader wrote it.
               (author.id = target_participant.id) AS own_agent,
               -- It is addressed to the reader (addressed_to, which the
               -- tenant/0162 trigger fills from sent_to_id).
               (target_participant.id = ANY(message_group.addressed_to)) AS addressed,
               -- Agent-to-agent side talk (ADR-0050 decision 7d).
               (message_group.visibility = 'side') AS side,
               -- Written after the reader joined the conversation.
               (message_group.created_at >= target_mapping.created_at) AS after_joined,
               -- The reader answered it, or a message to the reader replied
               -- to it: `addressed_only` keeps the message each one replied to.
               -- The ARRAY names no column of message_group, so it is one
               -- InitPlan read once per resolve, not a probe per history row.
               (message_group.id = ANY(ARRAY(
                   SELECT reader_reply.reply_to_id
                   FROM chat_message_group AS reader_reply
                   WHERE reader_reply.conversation_id = conversation.id
                     AND reader_reply.reply_to_id IS NOT NULL
                     AND (reader_reply.author_participant_id = target_participant.id
                          OR target_participant.id = ANY(reader_reply.addressed_to))
               ))) AS answered_by_reader,
               -- END shared reader view facts
               -- ADR-0050 decision 9a (issue 1603): only the READER's own
               -- answers are `assistant`. Before this, every non-user author
               -- was an unnamed `assistant`, so in a conversation with several
               -- agents the reader took a peer's words for its own. A peer's
               -- message is user-role and carries its author in
               -- `additional_kwargs.elitea_author`; the worker frames it as a
               -- labelled, untrusted message. A person other than the one
               -- asking is labelled the same way (kind `person`). The asking
               -- person's own messages and the reader's own answers carry an
               -- empty `additional_kwargs`, as before, so a one-person,
               -- one-agent conversation projects byte for byte as it did.
               -- A participant with no name gets an empty one: the worker's
               -- envelope, shared with the desktop seed, names it `unknown`.
               -- ADR-0058 E1.18a (#2566): `record` (the message group) and
               -- `author_is_actor` (its sender is the ASKING user: the same
               -- participant test as the own-message branch) ride every named author, so the worker can
               -- copy them into the envelope header; never from the client.
               CASE
                   WHEN author.entity_name = 'user' THEN 'user'
                   WHEN author.id = target_participant.id THEN 'assistant'
                   ELSE 'user'
               END AS role,
               CASE
                   -- Sent to people, not asked of the reader: always named, even
                   -- when the asking person wrote it, and marked as such.
                   WHEN message_group.meta ->> 'people_only' = 'true'
                   THEN jsonb_build_object(
                       'elitea_author', jsonb_build_object(
                           'kind', 'person',
                           'name', COALESCE(
                               NULLIF(btrim(author.meta ->> 'user_name'), ''),
                               NULLIF(btrim(author.entity_meta ->> 'user_name'), ''),
                               ''
                           ),
                           'record', message_group.id::text,
                           'author_is_actor', COALESCE(author.id = author_participant.id, false)
                       ),
                       'elitea_addressed', 'people'
                   )
                   WHEN author.id = author_participant.id
                     OR author.id = target_participant.id
                   THEN '{}'::jsonb
                   WHEN author.entity_name = 'user'
                   THEN jsonb_build_object('elitea_author', jsonb_build_object(
                       'kind', 'person',
                       'name', COALESCE(
                           NULLIF(btrim(author.meta ->> 'user_name'), ''),
                           NULLIF(btrim(author.entity_meta ->> 'user_name'), ''),
                           ''
                       ),
                       'record', message_group.id::text,
                       'author_is_actor', COALESCE(author.id = author_participant.id, false)
                   ))
                   ELSE jsonb_build_object('elitea_author', jsonb_build_object(
                       'kind', 'agent',
                       'name', COALESCE(
                           NULLIF(btrim(author.meta ->> 'name'), ''),
                           NULLIF(btrim(author.entity_meta ->> 'name'), ''),
                           ''
                       ),
                       'record', message_group.id::text,
                       'author_is_actor', false
                   ))
               END AS additional_kwargs,
               jsonb_agg(
                   item_chunk.chunk
                   ORDER BY message_item.order_index, message_item.seq,
                            item_chunk.chunk_index
               ) AS content
        FROM chat_message_group AS message_group
        JOIN chat_participants AS author
          ON author.id = message_group.author_participant_id
        JOIN chat_message_items AS message_item
          ON message_item.message_group_id = message_group.id
         AND message_item.item_type IN ('text_message', 'attachment_message', 'canvas_message')
        LEFT JOIN chat_messages_text AS message_text
          ON message_text.id = message_item.id
        LEFT JOIN chat_messages_attachment AS message_attachment
          ON message_attachment.id = message_item.id
        -- A CANVAS contributes its NEWEST version, as the legacy history does
        -- (elitea_core/utils/chat_history.py:57-66, `message.latest_version`).
        -- Carving an answer into a canvas DELETES the text item it came from
        -- (ConversationsRepo.CreateCanvas), so without this branch the words
        -- the user is looking at would vanish from the model's view of the
        -- conversation. Newest = the read path's own order (readCanvas:
        -- created_at DESC, id DESC).
        LEFT JOIN LATERAL (
            SELECT canvas_version.canvas_content, canvas_version.code_language,
                   octet_length(canvas_version.canvas_content) AS content_bytes
            FROM chat_canvas_versions AS canvas_version
            WHERE message_item.item_type = 'canvas_message'
              AND canvas_version.canvas_item_id = message_item.id
            ORDER BY canvas_version.created_at DESC, canvas_version.seq DESC
            LIMIT 1
        ) AS message_canvas ON TRUE
        LEFT JOIN chat_messages_canvas AS message_canvas_meta
          ON message_item.item_type = 'canvas_message'
         AND message_canvas_meta.id = message_item.id
        -- CANVAS TEXT IS BOUNDED, and the bound is EXPLICIT to the model.
        --
        -- The worker fetches this history under a 256 KiB ceiling (see the
        -- attachment bound below), and a canvas is user-editable text with no
        -- natural size: unbounded, one large document made every later turn
        -- of its conversation fail — unrecoverably, because history only
        -- grows. Writes are capped at 64 KiB per canvas
        -- (conversations.MaxCanvasContentBytes), and here the NEWEST canvases
        -- are carried in full while their combined size stays within a 64 KiB
        -- budget (65536 below; the same constant). Worst case, 128 KiB of
        -- attachment text plus 64 KiB of canvas text, which leaves a quarter
        -- of the worker's ceiling to the conversation's own words and the
        -- JSON framing.
        --
        -- A canvas past the budget is NOT silently dropped (the owner rejected
        -- silent truncation): it is replaced by a marker naming the canvas and
        -- its size, so the model knows the document exists and was withheld,
        -- and can say so rather than answer as if it had never been written.
        --
        -- `canvas_budget.bytes` is the size of this canvas plus every canvas
        -- positioned after it in the conversation (newest-first prefix sum,
        -- the attachment bound's own ordering). Counting a canvas after the
        -- current question too only ever withholds more, never less.
        LEFT JOIN LATERAL (
            SELECT COALESCE(sum(octet_length(newer_version.canvas_content)), 0) AS bytes
            FROM chat_message_items AS newer_item
            JOIN chat_message_group AS newer_group
              ON newer_group.id = newer_item.message_group_id
            CROSS JOIN LATERAL (
                SELECT newest.canvas_content
                FROM chat_canvas_versions AS newest
                WHERE newest.canvas_item_id = newer_item.id
                ORDER BY newest.created_at DESC, newest.seq DESC
                LIMIT 1
            ) AS newer_version
            WHERE message_item.item_type = 'canvas_message'
              AND newer_group.conversation_id = conversation.id
              AND newer_item.item_type = 'canvas_message'
              AND (newer_group.created_at, newer_group.seq, newer_item.order_index, newer_item.seq)
                >= (message_group.created_at, message_group.seq, message_item.order_index, message_item.seq)
        ) AS canvas_budget ON TRUE
        -- THE FENCE IS ONE BACKTICK LONGER than the longest backtick run in
        -- the content (and never shorter than the legacy three), so a canvas
        -- that itself holds a fenced block cannot close the fence early and
        -- spill the rest of the document out of it.
        LEFT JOIN LATERAL (
            SELECT repeat(chr(96), GREATEST(3, COALESCE(max(length(backtick_run.run[1])), 0) + 1)) AS marks
            FROM regexp_matches(message_canvas.canvas_content, chr(96) || '+', 'g') AS backtick_run(run)
        ) AS canvas_fence ON TRUE
        CROSS JOIN LATERAL (
            SELECT jsonb_build_object(
                       'type', 'text',
                       'text', '[Sent to people only: this message is for the people it @mentions and was not addressed to you.]'
                   ) AS chunk,
                   -1 AS chunk_index
            WHERE message_item.item_type = 'text_message'
              AND message_item.order_index = 0
              AND message_group.meta ->> 'people_only' = 'true'
              AND COALESCE(message_text.content, '') <> ''
            UNION ALL
            SELECT jsonb_build_object(
                       'type', 'text', 'text', message_text.content
                   ) AS chunk,
                   0 AS chunk_index
            WHERE message_item.item_type = 'text_message'
              AND COALESCE(message_text.content, '') <> ''
            UNION ALL
            -- The legacy rendering: a canvas with a language is fenced as
            -- ```<lang>\n\n<content>\n\n``` (a longer fence when the content
            -- holds backticks, see canvas_fence) and one without is its
            -- content. A canvas past the history budget is a marker instead
            -- (see canvas_budget). The one deviation is `document` (#879, a type
            -- the legacy runtime never had): its content IS the prose of the answer in Markdown,
            -- so it goes in as that prose rather than as a code block of a
            -- language no model knows. chr(96) is the backtick, spelled that
            -- way because sqlc embeds this text in a Go raw string.
            SELECT jsonb_build_object(
                       'type', 'text',
                       'text', CASE
                           WHEN canvas_budget.bytes > 65536
                           THEN '[Canvas "' || COALESCE(NULLIF(message_canvas_meta.name, ''), 'Untitled')
                                || '" (' || message_canvas.content_bytes::text
                                || ' bytes) is not included in this history: the conversation''s canvases exceed the '
                                || '65536-byte budget for canvas text, and only the newest canvases that fit are shown. '
                                || 'The user can still see and edit it in the conversation.]'
                           WHEN COALESCE(message_canvas.code_language, '') IN ('', 'document')
                           THEN message_canvas.canvas_content
                           ELSE canvas_fence.marks || message_canvas.code_language || chr(10) || chr(10)
                                || message_canvas.canvas_content || chr(10) || chr(10) || canvas_fence.marks
                       END
                   ) AS chunk,
                   0 AS chunk_index
            WHERE message_item.item_type = 'canvas_message'
              AND COALESCE(message_canvas.canvas_content, '') <> ''
            UNION ALL
            -- ADR-0058 E1.18a (#2566): an attachment's header marker gets
            -- the attachment's source record (its message group) and
            -- whether its sender is the ASKING user, computed here per run
            -- from the participant rows, never stored: the same file read in
            -- another user's run is not that user's own.
            SELECT CASE
                       WHEN jsonb_typeof(attachment_chunk.value -> 'elitea_attachment') = 'object'
                       THEN jsonb_set(
                           attachment_chunk.value, '{elitea_attachment}',
                           (attachment_chunk.value -> 'elitea_attachment') || jsonb_build_object(
                               'record', message_group.id::text,
                               'author_is_actor', COALESCE(author.id = author_participant.id, false)
                           )
                       )
                       ELSE attachment_chunk.value
                   END,
                   attachment_chunk.ordinality::integer
            FROM jsonb_array_elements(
                     CASE
                         WHEN message_item.item_type = 'attachment_message'
                          AND jsonb_typeof(
                                  COALESCE(message_attachment.content::jsonb, 'null'::jsonb)
                              ) = 'array'
                          -- ONLY THE FOUR NEWEST ATTACHMENTS CONTRIBUTE THEIR
                          -- CONTENT, and this bound is load-bearing rather than
                          -- tasteful.
                          --
                          -- #607 stores up to 32 KiB of extracted text per
                          -- attachment. This projection feeds chat_history,
                          -- chat_history is the agent input bundle, and the
                          -- WORKER fetches that bundle under a 256 KiB ceiling
                          -- (content_max_body_bytes -> _V1_INPUT_CONTENT_BYTES,
                          -- serve.py:982; it raises above it,
                          -- transport/input_content.py:169,250,260). elitea-main
                          -- allows 1 MiB (MaxAgentExecutionInputBytes), so
                          -- nothing on this side would have refused the frame
                          -- first. Unbounded, a user who attached ~8 documents
                          -- over a session pushed the bundle past 256 KiB and
                          -- then EVERY further turn in that conversation failed
                          -- — unrecoverably, because history only grows, so the
                          -- conversation had to be abandoned.
                          --
                          -- Four newest x 32 KiB = 128 KiB worst case, half the
                          -- worker's ceiling, leaving the rest to the text of
                          -- the conversation itself.
                          --
                          -- NEWEST rather than oldest: a follow-up question is
                          -- about the file just attached. An older attachment
                          -- still appears in the transcript and still carries
                          -- its header chunk here (only the CONTENT is
                          -- withheld), so the model is told the file exists and
                          -- that read tools are available — the pre-#607
                          -- behaviour, which is the right thing to degrade to.
                          AND (
                              SELECT count(*)
                              FROM chat_message_items AS newer_item
                              JOIN chat_message_group AS newer_group
                                ON newer_group.id = newer_item.message_group_id
                              WHERE newer_group.conversation_id = conversation.id
                                AND newer_item.item_type = 'attachment_message'
                                AND (newer_group.created_at, newer_group.seq, newer_item.order_index, newer_item.seq)
                                  > (message_group.created_at, message_group.seq, message_item.order_index, message_item.seq)
                          ) < 4
                         THEN message_attachment.content::jsonb
                         ELSE '[]'::jsonb
                     END
                 ) WITH ORDINALITY AS attachment_chunk(value, ordinality)
            -- AN EMBEDDED IMAGE IS NOT CARRIED FORWARD.
            --
            -- #979 appends an `image_url` chunk carrying the picture's base64
            -- bytes to the attachment's stored `content`. That chunk belongs
            -- to the turn it was attached on — admission splices it into
            -- `input_attachments` from memory (currentTurnInputAttachments)
            -- and never reads it back from here.
            --
            -- Letting it ride this projection put a data URL into EVERY later
            -- turn of the conversation. The bound above withholds a fourth
            -- older attachment's text, which is 32 KiB; an image is up to a
            -- third again of its raw cap once base64'd, so four of them alone
            -- exceed the worker's whole 256 KiB fetch ceiling and the
            -- conversation becomes unrecoverable — history only grows. It is
            -- also the one chunk type whose omission costs nothing the model
            -- can act on: the file's HEADER chunk still says a picture was
            -- attached, names it, and says a file-reading tool can open it.
            WHERE attachment_chunk.value ->> 'type' IS DISTINCT FROM 'image_url'
        ) AS item_chunk
        WHERE message_group.conversation_id = conversation.id
          AND message_group.created_at < COALESCE(
              (
                  SELECT current_question.created_at
                  FROM chat_message_group AS current_question
                  WHERE current_question.conversation_id = conversation.id
                    AND current_question.id = sqlc.arg(question_id)::uuid
              ),
              statement_timestamp() AT TIME ZONE 'UTC'
          )
          -- Keep failed or abandoned executions from leaving an orphan user
          -- instruction in the rebuilt ad-hoc session. See the application
          -- projection above for the paired-turn invariant.
          AND (
              (
                  author.entity_name <> 'user'
                  AND NOT message_group.is_streaming
                  AND COALESCE(message_group.meta ->> 'is_error', 'false') = 'false'
              )
              OR (
                  author.entity_name = 'user'
                  AND EXISTS (
                      SELECT 1
                      FROM chat_message_group AS completed_reply
                      JOIN chat_participants AS completed_reply_author
                        ON completed_reply_author.id = completed_reply.author_participant_id
                       AND completed_reply_author.entity_name <> 'user'
                      -- A reply is "completed" when it holds words the model
                      -- will be shown: a non-empty text item, or a canvas whose
                      -- newest version is non-empty. "Open as document" carves
                      -- the WHOLE answer into one canvas and leaves no text
                      -- item at all; testing text alone dropped the question
                      -- that answer replied to from every later turn.
                      JOIN chat_message_items AS completed_reply_item
                        ON completed_reply_item.message_group_id = completed_reply.id
                       AND (
                           (
                               completed_reply_item.item_type = 'text_message'
                               AND EXISTS (
                                   SELECT 1
                                   FROM chat_messages_text AS completed_reply_text
                                   WHERE completed_reply_text.id = completed_reply_item.id
                                     AND COALESCE(completed_reply_text.content, '') <> ''
                               )
                           )
                           OR (
                               completed_reply_item.item_type = 'canvas_message'
                               AND COALESCE((
                                   SELECT completed_reply_canvas.canvas_content
                                   FROM chat_canvas_versions AS completed_reply_canvas
                                   WHERE completed_reply_canvas.canvas_item_id = completed_reply_item.id
                                   ORDER BY completed_reply_canvas.created_at DESC, completed_reply_canvas.seq DESC
                                   LIMIT 1
                               ), '') <> ''
                           )
                       )
                      WHERE completed_reply.conversation_id = conversation.id
                        AND completed_reply.reply_to_id = message_group.id
                        AND NOT completed_reply.is_streaming
                        AND COALESCE(completed_reply.meta ->> 'is_error', 'false') = 'false'
                        AND completed_reply.created_at < COALESCE(
                            (
                                SELECT current_question.created_at
                                FROM chat_message_group AS current_question
                                WHERE current_question.conversation_id = conversation.id
                                  AND current_question.id = sqlc.arg(question_id)::uuid
                            ),
                            statement_timestamp() AT TIME ZONE 'UTC'
                        )
                  )
              )
              -- A message the person wrote to PEOPLE (a people-only post,
              -- PostHumanMessage) never gets a reply, so the pair rule above
              -- would drop it from every later turn. It is a visible message
              -- like any other person's (ADR-0050 decision 9a), identified by
              -- the marker its writer sets, NOT by "a user group with no
              -- reply": that would bring back the question of a failed or
              -- aborted turn.
              OR (
                  author.entity_name = 'user'
                  AND message_group.reply_to_id IS NULL
                  AND message_group.meta ->> 'people_only' = 'true'
              )
          )
        GROUP BY message_group.id, message_group.created_at, message_group.seq,
                 message_group.sent_to_id, message_group.reply_to_id, author.id,
                 message_group.addressed_to, message_group.visibility
    ) AS history_group
    WHERE jsonb_array_length(history_group.content) > 0
) AS current_history ON TRUE
WHERE conversation.id = sqlc.arg(conversation_id)
  AND jsonb_typeof(COALESCE(conversation.meta -> 'internal_tools', '[]'::jsonb)) = 'array'
  AND NOT EXISTS (
      SELECT 1
      FROM jsonb_array_elements(
          CASE
              WHEN jsonb_typeof(COALESCE(conversation.meta -> 'internal_tools', '[]'::jsonb)) = 'array'
              THEN COALESCE(conversation.meta -> 'internal_tools', '[]'::jsonb)
              ELSE '[]'::jsonb
          END
      ) AS internal_tool(value)
      WHERE jsonb_typeof(internal_tool.value) <> 'string'
         OR internal_tool.value #>> '{}' NOT IN (
                 -- The platform's authorable internal-tool catalogue (the agent
                 -- form's own list plus ask_user). Admission means "the product
                 -- can do this": the Python worker serves the whole set and the
                 -- native runtime skips what it lacks with a logged
                 -- agent_internal_tool_skipped — so a form toggle can no longer
                 -- make the resolver return zero rows and every send answer 422.
                 'ask_user', 'attachments', 'data_analysis', 'image_generation',
                 'internal_mcp', 'lazy_tools_mode', 'planner', 'project_context_builder',
                 'pyodide', 'skills_builder', 'subagents', 'swarm', 'web_search'
             )
  )
  AND COALESCE(
      conversation.meta #>> '{context_analytics,last_summarization,summary_content}',
      ''
  ) = ''
  -- #946: the project_context ADMISSION GATE that used to live here is gone.
  -- It read NOT EXISTS (SELECT 1 FROM configuration WHERE type = 'project_context'
  -- AND enabled AND content <> ''), so a project whose Settings > Project Context
  -- was enabled and non-empty resolved ZERO rows here and every send in it answered
  -- 422 unsupported_agent_execution — including the send that would have edited the
  -- context back off. It existed only because project-context INJECTION was
  -- unimplemented, and failing closed was preferred to running a turn that silently
  -- ignored the project's context. Injection now exists: the start path reads the
  -- row (internal/infra/db/repos.ProjectContextRepo) and splices its content onto
  -- the turn's instructions field — the same field memory recall rides
  -- (internal/application/agentexecution/projectcontext.go) — so the gate has
  -- nothing left to protect and is a refusal with no cause.
  AND NOT EXISTS (
      SELECT 1
      FROM chat_participant_mapping AS unsupported_mapping
      JOIN chat_participants AS unsupported_participant
        ON unsupported_participant.id = unsupported_mapping.participant_id
      WHERE unsupported_mapping.conversation_id = conversation.id
        AND unsupported_participant.entity_name NOT IN ('user', 'dummy', 'toolkit', 'application')
  )
  AND NOT EXISTS (
      SELECT 1
      FROM chat_participant_mapping AS invalid_toolkit_mapping
      JOIN chat_participants AS invalid_toolkit_participant
        ON invalid_toolkit_participant.id = invalid_toolkit_mapping.participant_id
       AND invalid_toolkit_participant.entity_name = 'toolkit'
      LEFT JOIN elitea_tools AS invalid_toolkit
        ON invalid_toolkit.id::text = invalid_toolkit_participant.entity_meta ->> 'id'
      WHERE invalid_toolkit_mapping.conversation_id = conversation.id
        AND (
            invalid_toolkit_participant.entity_meta ->> 'project_id'
                IS DISTINCT FROM (sqlc.arg(project_id)::uuid)::text
            OR COALESCE(invalid_toolkit_participant.entity_meta ->> 'id', '') !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
            OR invalid_toolkit.type = 'application'
        )
  )
  AND NOT EXISTS (
      SELECT 1
      FROM chat_participant_mapping AS invalid_application_mapping
      JOIN chat_participants AS invalid_application_participant
        ON invalid_application_participant.id = invalid_application_mapping.participant_id
       AND invalid_application_participant.entity_name = 'application'
      LEFT JOIN application_versions AS invalid_application_version
        ON invalid_application_version.application_id::text
            = invalid_application_participant.entity_meta ->> 'id'
       AND invalid_application_version.id::text
            = invalid_application_mapping.entity_settings ->> 'version_id'
      WHERE invalid_application_mapping.conversation_id = conversation.id
        AND (
            invalid_application_participant.entity_meta ->> 'project_id'
                IS DISTINCT FROM (sqlc.arg(project_id)::uuid)::text
            OR COALESCE(invalid_application_participant.meta ->> 'name', '') = ''
            OR invalid_application_version.id IS NULL
            OR jsonb_typeof(COALESCE(invalid_application_version.meta -> 'internal_tools', '[]'::jsonb)) <> 'array'
            -- The CASE repeats the type test the disjunct above already made, and
            -- it is not redundant: PostgreSQL does not promise the terms of an OR
            -- are evaluated in written order, so a `meta.internal_tools` that is
            -- JSON null, a string, a number or an object can reach
            -- `jsonb_array_elements` and raise 22023 "cannot extract elements from
            -- a scalar" — turning this deliberate participant REFUSAL (a 422
            -- classification) into a 500. The ELSE arm cannot change the answer:
            -- whenever it is taken the preceding disjunct is already true, so the
            -- participant stays invalid. Same guard shape as the positive clauses
            -- in ResolveCurrentApplicationTurn / ResolveCurrentAdhocTurn.
            OR EXISTS (
                SELECT 1
                FROM jsonb_array_elements(
                    CASE
                        WHEN jsonb_typeof(COALESCE(invalid_application_version.meta -> 'internal_tools', '[]'::jsonb)) = 'array'
                        THEN COALESCE(invalid_application_version.meta -> 'internal_tools', '[]'::jsonb)
                        ELSE '[]'::jsonb
                    END
                ) AS invalid_internal_tool(value)
                WHERE jsonb_typeof(invalid_internal_tool.value) <> 'string'
                   OR invalid_internal_tool.value #>> '{}' NOT IN (
                 -- The platform's authorable internal-tool catalogue (the agent
                 -- form's own list plus ask_user). Admission means "the product
                 -- can do this": the Python worker serves the whole set and the
                 -- native runtime skips what it lacks with a logged
                 -- agent_internal_tool_skipped — so a form toggle can no longer
                 -- make the resolver return zero rows and every send answer 422.
                 'ask_user', 'attachments', 'data_analysis', 'image_generation',
                 'internal_mcp', 'lazy_tools_mode', 'planner', 'project_context_builder',
                 'pyodide', 'skills_builder', 'subagents', 'swarm', 'web_search'
             )
            )
        )
  )
  AND NOT EXISTS (
      SELECT 1
      FROM chat_message_group AS pending_response
      WHERE pending_response.conversation_id = conversation.id
        AND pending_response.is_streaming
        AND NOT EXISTS (
            SELECT 1
            FROM chat_message_group AS newer_response
            WHERE newer_response.conversation_id = pending_response.conversation_id
              AND newer_response.reply_to_id IS NOT NULL
              AND (
                  newer_response.created_at > pending_response.created_at
                  OR (
                      newer_response.created_at = pending_response.created_at
                      AND newer_response.seq > pending_response.seq
                  )
              )
        )
        AND NOT EXISTS (
            SELECT 1
            FROM chat_message_group AS retried_question
            WHERE retried_question.id = pending_response.reply_to_id
              AND retried_question.id = sqlc.arg(question_id)::uuid
        )
  )
  AND NOT EXISTS (
      SELECT 1
      FROM chat_message_group AS historical_group
      JOIN chat_message_items AS historical_item
        ON historical_item.message_group_id = historical_group.id
      WHERE historical_group.conversation_id = conversation.id
        AND historical_group.created_at < COALESCE(
            (
                SELECT current_question.created_at
                FROM chat_message_group AS current_question
                WHERE current_question.conversation_id = conversation.id
                  AND current_question.id = sqlc.arg(question_id)::uuid
            ),
            statement_timestamp() AT TIME ZONE 'UTC'
        )
        AND (
            -- #606: `attachment_message` is NOT here any more, and that
            -- removal is load-bearing rather than tidying.
            --
            -- This gate refuses a conversation whose history contains an item
            -- type this parity slice cannot serve. `attachment_message`
            -- belonged in it only because nothing in this service could
            -- produce one, so the type meant "a legacy-era conversation".
            -- Admission now WRITES those items, so leaving it here made the
            -- gate read its own output: the turn carrying the file was
            -- admitted and the NEXT turn on that conversation was refused.
            -- Attaching a file ended the conversation.
            --
            -- Allowing it is not a claim that the attachment reaches the
            -- model. It does not: input_attachments is still hardcoded empty
            -- (application/agentexecution/{start,adhoc}.go) and no document
            -- text is extracted. It is a claim that a follow-up turn is in
            -- EXACTLY the position it was in before #606 — proceeding without
            -- the file — which is strictly better than refusing it outright.
            --
            -- `canvas_message` is NOT here any more either: the history
            -- projection above serves a canvas's newest version to the
            -- model, so the turn answers the conversation on screen. Gating it
            -- made every canvas — "Open as document" included — end the
            -- conversation: the next send answered 422 "This agent turn
            -- requires the current execution path."
            --
            -- `context_message` stays: it changes what the model must be
            -- shown, and this projection does not render it, so serving a turn
            -- without it would answer a different conversation than the one
            -- on screen.
            (
                historical_item.item_type = 'context_message'
                AND NOT EXISTS (
                    SELECT 1
                    FROM chat_messages_context AS historical_context
                    WHERE historical_context.id = historical_item.id
                      AND historical_context.context_type = 'support_assistant_context'
                      AND jsonb_typeof(historical_context.context_data) = 'object'
                      AND historical_context.context_data ->> 'user_id'
                          = sqlc.arg(actor_user_id)::uuid::text
                      AND historical_context.context_data ->> 'project_id'
                          = sqlc.arg(project_id)::uuid::text
                      AND historical_context.context_data - 'user_id' - 'project_id' = '{}'::jsonb
                )
            )
        )
  )
ORDER BY target_participant.seq
LIMIT 1;

-- name: CountConversationAgentParticipants :one
--
-- How many agent participants (`application` rows) the conversation holds.
--
-- ADR-0050 phase 0 (issue 1602). An ad-hoc start with no `participant_id`
-- resolves to the conversation's `dummy` participant (ResolveCurrentAdhocTurn
-- accepts 0 and matches any dummy). In a conversation that holds several
-- agents that is a silent misroute: the person wrote to "the agents" and a
-- plain model answered. The start path reads this count and refuses such a
-- start with `agent_target_required` instead of guessing.
SELECT COUNT(*)::integer AS agent_participants
FROM chat_conversations AS conversation
JOIN chat_participant_mapping AS mapping
  ON mapping.conversation_id = conversation.id
JOIN chat_participants AS participant
  ON participant.id = mapping.participant_id
 AND participant.entity_name = 'application'
WHERE conversation.id = sqlc.arg(conversation_id);

-- name: CurrentConversationResponseSettling :one
--
-- Is a response in this conversation still marked as being written?
--
-- WHY THIS EXISTS, and why it is not the overlap gate itself. The overlap gate
-- lives twice, in the WHERE of ResolveCurrentApplicationTurn /
-- ResolveCurrentAdhocTurn and again in InsertCurrentApplicationTurn /
-- InsertCurrentAdhocTurn, where it is race-free. Neither can say WHY it matched
-- nothing: both simply return no rows, and the caller answers 422
-- `unsupported_agent_execution` for all ~25 reasons at once.
--
-- One of those reasons is not a refusal at all, it is a WINDOW. The browser
-- ends a turn on the `pipeline_finish` node event (the client predicate is
-- apps/elitea-web/src/features/chat-messages/lib/chatStreamTurnEnd.ts) and
-- re-enables the composer there. `is_streaming` is only cleared later, by
-- FinalizeCurrentAgentFullMessage, when the WORKER's separate terminal output
-- frame is projected. Measured on the standalone stack: `pipeline_finish`
-- durable at 21:53:47.319, composer released at ~.55, second send at .621,
-- `is_streaming` cleared at .824 — the second turn was refused 422 inside a
-- ~500ms window in which the product had already invited it.
--
-- This probe answers only "is that window open", so the start path can WAIT for
-- it to close rather than refusing a turn the user was invited to send. It is
-- deliberately BROADER than the gate (no newest-response or retried-question
-- narrowing): a superset only ever costs a bounded wait that then falls through
-- to the same answer, whereas restating those sub-clauses would put a third
-- copy of the gate in the tree for them to drift apart.
SELECT EXISTS (
    SELECT 1
    FROM chat_conversations AS conversation
    JOIN chat_message_group AS response
      ON response.conversation_id = conversation.id
    WHERE conversation.id = sqlc.arg(conversation_id)
      AND response.is_streaming
)::boolean AS settling;

-- name: ResolveCurrentRegeneration :one
SELECT conversation.id AS conversation_id,
       question.id AS question_id,
       response.author_participant_id AS target_participant_id,
       response.is_streaming AS response_is_streaming,
       CASE response_author.entity_name
           WHEN 'application' THEN 'application'
           WHEN 'dummy' THEN 'adhoc'
       END::text AS regeneration_kind,
       question_text.content::text AS user_input,
       -- #1903, #1944: this answer's own turn wrote its question. A later
       -- addressed agent answers the person's existing question instead,
       -- which is in its history already. The answer records it at start
       -- (meta.question_own); for an answer from before that, no earlier
       -- answer replying to the question is the heuristic fallback.
       COALESCE(
           CASE WHEN jsonb_typeof(response.meta -> 'question_own') = 'boolean'
                THEN (response.meta ->> 'question_own')::boolean END,
           NOT EXISTS (
               SELECT 1
               FROM chat_message_group AS earlier_answer
               WHERE earlier_answer.reply_to_id = question.id
                 AND earlier_answer.conversation_id = conversation.id
                 AND earlier_answer.seq < response.seq
           )
       )::boolean AS question_is_own,
       -- #1869: the session thread the answer ran in, so a regeneration keeps it
       -- ("" for an answer that settled none).
       COALESCE(response.meta ->> 'thread_id', '')::text AS thread_id,
       -- #3137: ANOTHER turn of this conversation is still being written (for
       -- example the automatic continuation that Run to completion appends,
       -- ADR-0045). The turn resolve that follows (ResolveCurrentAdhocTurn /
       -- ResolveCurrentApplicationTurn) refuses that case with no row, and the
       -- route used to answer it as a plain 422 `unsupported_agent_execution`.
       -- It is a wait, not a refusal, so the route answers it as the retryable
       -- 409. The shape is the overlap gate's own: a streaming response that
       -- is the newest one and does not answer the question regenerated here.
       EXISTS (
           SELECT 1
           FROM chat_message_group AS pending_response
           WHERE pending_response.conversation_id = conversation.id
             AND pending_response.is_streaming
             AND pending_response.id <> response.id
             AND pending_response.reply_to_id IS DISTINCT FROM question.id
             AND NOT EXISTS (
                 SELECT 1
                 FROM chat_message_group AS newer_response
                 WHERE newer_response.conversation_id = pending_response.conversation_id
                   AND newer_response.reply_to_id IS NOT NULL
                   AND (
                       newer_response.created_at > pending_response.created_at
                       OR (
                           newer_response.created_at = pending_response.created_at
                           AND newer_response.seq > pending_response.seq
                       )
                   )
             )
       )::boolean AS other_turn_in_flight
FROM chat_message_group AS response
JOIN chat_conversations AS conversation
  ON conversation.id = response.conversation_id
JOIN chat_message_group AS question
  ON question.id = response.reply_to_id
 AND question.conversation_id = conversation.id
JOIN chat_participants AS question_author
  ON question_author.id = question.author_participant_id
 AND question_author.entity_name = 'user'
JOIN chat_participants AS response_author
  ON response_author.id = response.author_participant_id
 AND response_author.entity_name IN ('application', 'dummy')
JOIN chat_participant_mapping AS actor_mapping
  ON actor_mapping.conversation_id = conversation.id
JOIN chat_participants AS actor_participant
  ON actor_participant.id = actor_mapping.participant_id
 AND actor_participant.entity_name = 'user'
 AND actor_participant.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
JOIN LATERAL (
    SELECT text_item.content
    FROM chat_message_items AS item
    JOIN chat_messages_text AS text_item ON text_item.id = item.id
    WHERE item.message_group_id = question.id
      AND item.item_type = 'text_message'
    ORDER BY item.order_index DESC, item.seq DESC
    LIMIT 1
) AS question_text ON TRUE
WHERE response.id = sqlc.arg(response_message_id)::uuid
  AND (
      conversation.author_id = sqlc.arg(actor_user_id)::uuid
      OR question_author.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
  )
  AND (
      response_author.entity_name = 'dummy'
      OR (
          response_author.entity_name = 'application'
          AND (response_author.entity_meta ->> 'project_id')::uuid = sqlc.arg(project_id)::uuid
      )
  )
  AND NOT EXISTS (
      SELECT 1
      FROM chat_message_items AS unsupported_question_item
      WHERE unsupported_question_item.message_group_id = question.id
        -- #606: `attachment_message` is in this allow-list because admission WRITES
        -- those items onto the question group. Before #606 nothing could produce one,
        -- so its absence here meant "a legacy-era question this path cannot
        -- serve"; after #606 it meant "any turn that carried a file can never be
        -- resumed or regenerated" — this gate refusing rows the admission it
        -- follows had just created.
        --
        -- Same reasoning as the historical_group gates, and the same limit: allowing
        -- it is not a claim that the file is re-sent on a resume, only that its
        -- presence must not make the turn unresumable. The RESPONSE-side gate below
        -- stays strict, because nothing here writes attachment items onto a response
        -- group — the legacy runtime does, for agent-produced files
        -- (events/message_stream.py:107-120), and that is genuinely unported.
        AND unsupported_question_item.item_type NOT IN ('text_message', 'context_message', 'attachment_message')
  )
  -- #1098: a `canvas_message` on the answer does not block a regeneration.
  -- The canvas is the user's work, so ResetCurrentAgentResponse keeps it (and
  -- its versions) on the answer and replaces only the text around it.
  AND NOT EXISTS (
      SELECT 1
      FROM chat_message_items AS unsupported_response_item
      WHERE unsupported_response_item.message_group_id = response.id
        AND unsupported_response_item.item_type NOT IN ('text_message', 'canvas_message')
  );

-- name: LockCurrentAgentConversation :one
SELECT id
FROM chat_conversations
WHERE id = sqlc.arg(conversation_id)
FOR UPDATE;

-- name: ResolveCurrentContinuation :one
SELECT conversation.id AS conversation_id,
       question.id AS question_id,
       response.author_participant_id AS target_participant_id,
       CASE response_author.entity_name
           WHEN 'application' THEN 'application'
           WHEN 'dummy' THEN 'adhoc'
       END::text AS continuation_kind,
       question_text.content::text AS user_input,
       COALESCE(application_version.agent_type, '')::text AS agent_type,
       response.meta::text AS response_metadata_json,
       COALESCE(response.meta ->> 'thread_id', '')::text AS thread_id,
       COALESCE(response.meta ->> 'execution_generation', '')::text AS execution_generation,
       (response.meta -> 'hitl_interrupt')::text AS hitl_interrupt_json,
       pending_hitl.value::text AS hitl_interrupts_json
FROM chat_message_group AS response
JOIN chat_conversations AS conversation
  ON conversation.id = response.conversation_id
JOIN chat_message_group AS question
  ON question.id = response.reply_to_id
 AND question.conversation_id = conversation.id
JOIN chat_participants AS question_author
  ON question_author.id = question.author_participant_id
 AND question_author.entity_name = 'user'
JOIN chat_participants AS response_author
  ON response_author.id = response.author_participant_id
 AND response_author.entity_name IN ('application', 'dummy')
LEFT JOIN chat_participant_mapping AS application_mapping
  ON application_mapping.conversation_id = conversation.id
 AND application_mapping.participant_id = response_author.id
LEFT JOIN application_versions AS application_version
  ON application_version.id = (application_mapping.entity_settings ->> 'version_id')::uuid
 AND application_version.application_id = (response_author.entity_meta ->> 'id')::uuid
 AND response_author.entity_name = 'application'
JOIN chat_participant_mapping AS actor_mapping
  ON actor_mapping.conversation_id = conversation.id
JOIN chat_participants AS actor_participant
  ON actor_participant.id = actor_mapping.participant_id
 AND actor_participant.entity_name = 'user'
 AND actor_participant.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
JOIN LATERAL (
    SELECT text_item.content
    FROM chat_message_items AS item
    JOIN chat_messages_text AS text_item ON text_item.id = item.id
    WHERE item.message_group_id = question.id
      AND item.item_type = 'text_message'
    ORDER BY item.order_index DESC, item.seq DESC
    LIMIT 1
) AS question_text ON TRUE
CROSS JOIN LATERAL (
    SELECT CASE
        WHEN jsonb_typeof(response.meta -> 'hitl_interrupts') = 'array'
            THEN response.meta -> 'hitl_interrupts'
        WHEN jsonb_typeof(response.meta -> 'hitl_interrupt') = 'object'
            THEN jsonb_build_array(response.meta -> 'hitl_interrupt')
        ELSE '[]'::jsonb
    END AS value
) AS pending_hitl
WHERE conversation.id = sqlc.arg(conversation_id)
  AND response.id = sqlc.arg(response_message_id)::uuid
  AND NOT response.is_streaming
  AND (
      conversation.author_id = sqlc.arg(actor_user_id)::uuid
      OR question_author.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
  )
  AND (
      response_author.entity_name = 'dummy'
      OR (
          response_author.entity_name = 'application'
          AND (response_author.entity_meta ->> 'project_id')::uuid = sqlc.arg(project_id)::uuid
      )
  )
  AND jsonb_array_length(pending_hitl.value) BETWEEN 1 AND 16
  AND NOT EXISTS (
      SELECT 1
      FROM jsonb_array_elements(pending_hitl.value) AS interrupt(value)
      WHERE jsonb_typeof(interrupt.value) <> 'object'
         OR COALESCE(interrupt.value ->> 'interrupt_id', '') = ''
         OR COALESCE(interrupt.value ->> 'child_thread_id', '') <> ''
         OR COALESCE(interrupt.value ->> 'via_call_id', '') <> ''
         OR COALESCE(interrupt.value ->> '_via_call_id', '') <> ''
  )
  AND COALESCE(response.meta ->> 'thread_id', '') <> ''
  AND COALESCE(response.meta ->> 'execution_generation', '') <> ''
;

-- name: ResolveCurrentOutputLimitContinuation :one
SELECT conversation.id AS conversation_id,
       question.id AS question_id,
       response.author_participant_id AS target_participant_id,
       CASE response_author.entity_name
           WHEN 'application' THEN 'application'
           WHEN 'dummy' THEN 'adhoc'
       END::text AS continuation_kind,
       question_text.content::text AS user_input,
       COALESCE(response_text.content, '')::text AS truncated_content,
       COALESCE(response.meta ->> 'thread_id', '')::text AS thread_id,
       COALESCE(response.meta ->> 'execution_generation', '')::text AS execution_generation,
       CASE
           WHEN COALESCE(response.meta ->> 'output_limit_sequence', '') ~ '^[1-9][0-9]*$'
               THEN (response.meta ->> 'output_limit_sequence')::bigint
           ELSE 0::bigint
       END AS output_limit_sequence
FROM chat_message_group AS response
JOIN chat_conversations AS conversation
  ON conversation.id = response.conversation_id
JOIN chat_message_group AS question
  ON question.id = response.reply_to_id
 AND question.conversation_id = conversation.id
JOIN chat_participants AS question_author
  ON question_author.id = question.author_participant_id
 AND question_author.entity_name = 'user'
JOIN chat_participants AS response_author
  ON response_author.id = response.author_participant_id
 AND response_author.entity_name IN ('application', 'dummy')
JOIN chat_participant_mapping AS actor_mapping
  ON actor_mapping.conversation_id = conversation.id
JOIN chat_participants AS actor_participant
  ON actor_participant.id = actor_mapping.participant_id
 AND actor_participant.entity_name = 'user'
 AND actor_participant.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
LEFT JOIN LATERAL (
    SELECT text_item.content
    FROM chat_message_items AS item
    JOIN chat_messages_text AS text_item ON text_item.id = item.id
    WHERE item.message_group_id = question.id
      AND item.item_type = 'text_message'
    ORDER BY item.order_index DESC, item.seq DESC
    LIMIT 1
) AS question_text ON TRUE
JOIN LATERAL (
    SELECT string_agg(text_item.content, '' ORDER BY item.order_index, item.seq) AS content
    FROM chat_message_items AS item
    JOIN chat_messages_text AS text_item ON text_item.id = item.id
    WHERE item.message_group_id = response.id
      AND item.item_type = 'text_message'
) AS response_text ON TRUE
WHERE conversation.id = sqlc.arg(conversation_id)
  AND response.id = sqlc.arg(response_message_id)::uuid
  AND NOT response.is_streaming
  AND response.meta -> 'output_limit_reached' = 'true'::jsonb
  AND COALESCE(response.meta ->> 'output_limit_sequence', '') ~ '^[1-9][0-9]*$'
  AND COALESCE(response.meta ->> 'thread_id', '') <> ''
  AND COALESCE(response.meta ->> 'execution_generation', '') <> ''
  AND NOT (response.meta ? 'hitl_interrupt')
  AND NOT (response.meta ? 'hitl_interrupts')
  AND NOT (response.meta ? 'authorization_requests')
  AND NOT (response.meta ? 'fanout_parked_v1')
  AND (
      conversation.author_id = sqlc.arg(actor_user_id)::uuid
      OR question_author.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
  )
  AND (
      response_author.entity_name = 'dummy'
      OR (
          response_author.entity_name = 'application'
          AND (response_author.entity_meta ->> 'project_id')::uuid = sqlc.arg(project_id)::uuid
      )
  );

-- name: ResumeCurrentAgentOutputLimit :one
WITH resolved AS MATERIALIZED (
    SELECT response.id
    FROM chat_message_group AS response
    JOIN chat_conversations AS conversation
      ON conversation.id = response.conversation_id
    JOIN chat_message_group AS question
      ON question.id = response.reply_to_id
     AND question.conversation_id = conversation.id
    JOIN chat_participants AS question_author
      ON question_author.id = question.author_participant_id
     AND question_author.entity_name = 'user'
    JOIN chat_participants AS response_author
      ON response_author.id = response.author_participant_id
     AND response_author.id = sqlc.arg(target_participant_id)::uuid
    LEFT JOIN chat_participant_mapping AS application_mapping
      ON application_mapping.conversation_id = conversation.id
     AND application_mapping.participant_id = response_author.id
    LEFT JOIN application_versions AS application_version
      ON application_version.id = sqlc.arg(application_version_id)
     AND application_version.id = (application_mapping.entity_settings ->> 'version_id')::uuid
     AND application_version.application_id = sqlc.arg(application_id)
     AND application_version.application_id = (response_author.entity_meta ->> 'id')::uuid
    WHERE conversation.id = sqlc.arg(conversation_id)
      AND response.id = sqlc.arg(response_message_id)::uuid
      AND question.id = sqlc.arg(question_id)::uuid
      AND NOT response.is_streaming
      AND response.meta -> 'output_limit_reached' = 'true'::jsonb
      AND response.meta ->> 'output_limit_sequence' = sqlc.arg(output_limit_sequence)::bigint::text
      AND response.meta ->> 'execution_generation' = sqlc.arg(execution_generation)::text
      AND response.meta ->> 'thread_id' = sqlc.arg(thread_id)::text
      AND NOT (response.meta ? 'hitl_interrupt')
      AND NOT (response.meta ? 'hitl_interrupts')
      AND NOT (response.meta ? 'authorization_requests')
      AND NOT (response.meta ? 'fanout_parked_v1')
      AND (
          conversation.author_id = sqlc.arg(actor_user_id)::uuid
          OR question_author.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
      )
      AND (
          (
              sqlc.arg(continuation_kind)::text = 'adhoc'
              AND response_author.entity_name = 'dummy'
              AND sqlc.arg(application_id) = '00000000-0000-0000-0000-000000000000'::uuid
              AND sqlc.arg(application_version_id) = '00000000-0000-0000-0000-000000000000'::uuid
          )
          OR (
              sqlc.arg(continuation_kind)::text = 'application'
              AND response_author.entity_name = 'application'
              AND (response_author.entity_meta ->> 'project_id')::uuid = sqlc.arg(project_id)::uuid
              AND application_version.id IS NOT NULL
          )
      )
    FOR UPDATE OF response
), updated AS (
    UPDATE chat_message_group AS response
    SET meta = response.meta - 'output_limit_reached',
        is_streaming = TRUE,
        task_id = sqlc.arg(execution_id)::text,
        updated_at = (clock_timestamp() AT TIME ZONE 'UTC')
    FROM resolved
    WHERE response.id = resolved.id
    RETURNING response.id
)
SELECT updated.id AS response_message_group_id,
       updated.id AS response_message_id
FROM updated;

-- name: ResumeCurrentAgentHITL :one
WITH resolved AS MATERIALIZED (
    SELECT response.id, submitted.value AS decisions,
           response.meta::text AS previous_metadata_json, response.task_id AS previous_task_id,
           COALESCE(application_version.agent_type, '')::text AS agent_type
    FROM chat_message_group AS response
    JOIN chat_conversations AS conversation
      ON conversation.id = response.conversation_id
    JOIN chat_message_group AS question
      ON question.id = response.reply_to_id
     AND question.conversation_id = conversation.id
    JOIN chat_participants AS question_author
      ON question_author.id = question.author_participant_id
     AND question_author.entity_name = 'user'
    JOIN chat_participants AS response_author
      ON response_author.id = response.author_participant_id
     AND response_author.id = sqlc.arg(target_participant_id)::uuid
    LEFT JOIN chat_participant_mapping AS application_mapping
      ON application_mapping.conversation_id = conversation.id
     AND application_mapping.participant_id = response_author.id
    LEFT JOIN application_versions AS application_version
      ON application_version.id = sqlc.arg(application_version_id)
     AND application_version.id = (application_mapping.entity_settings ->> 'version_id')::uuid
     AND application_version.application_id = sqlc.arg(application_id)
     AND application_version.application_id = (response_author.entity_meta ->> 'id')::uuid
    CROSS JOIN LATERAL (
        SELECT CASE
            WHEN jsonb_typeof(response.meta -> 'hitl_interrupts') = 'array'
                THEN response.meta -> 'hitl_interrupts'
            WHEN jsonb_typeof(response.meta -> 'hitl_interrupt') = 'object'
                THEN jsonb_build_array(response.meta -> 'hitl_interrupt')
            ELSE '[]'::jsonb
        END AS value
    ) AS pending
    CROSS JOIN LATERAL (
        SELECT CASE
            WHEN jsonb_typeof(sqlc.arg(hitl_decisions)::jsonb) = 'array'
                THEN sqlc.arg(hitl_decisions)::jsonb
            ELSE '[]'::jsonb
        END AS value
    ) AS submitted
    WHERE conversation.id = sqlc.arg(conversation_id)
      AND response.id = sqlc.arg(response_message_id)::uuid
      AND question.id = sqlc.arg(question_id)::uuid
      AND NOT response.is_streaming
      AND response.meta ->> 'execution_generation' = sqlc.arg(execution_generation)::text
      AND response.meta ->> 'thread_id' = sqlc.arg(thread_id)::text
      AND jsonb_array_length(pending.value) BETWEEN 1 AND 16
      AND jsonb_array_length(submitted.value) = jsonb_array_length(pending.value)
      AND (
          SELECT count(DISTINCT interrupt.value ->> 'interrupt_id')
          FROM jsonb_array_elements(pending.value) AS interrupt(value)
      ) = jsonb_array_length(pending.value)
      AND (
          SELECT count(DISTINCT decision.value ->> 'interrupt_id')
          FROM jsonb_array_elements(submitted.value) AS decision(value)
      ) = jsonb_array_length(submitted.value)
      AND NOT EXISTS (
          SELECT 1
          FROM jsonb_array_elements(submitted.value) AS decision(value)
          WHERE jsonb_typeof(decision.value) <> 'object'
             OR COALESCE(decision.value ->> 'interrupt_id', '') = ''
             OR COALESCE(decision.value ->> 'action', '') = ''
             OR COALESCE(decision.value ->> 'child_thread_id', '') <> ''
             OR COALESCE(decision.value ->> 'via_call_id', '') <> ''
             OR COALESCE(decision.value ->> '_via_call_id', '') <> ''
      )
      AND NOT EXISTS (
          SELECT 1
          FROM jsonb_array_elements(pending.value) AS interrupt(value)
          WHERE jsonb_typeof(interrupt.value) <> 'object'
             OR COALESCE(interrupt.value ->> 'interrupt_id', '') = ''
             OR COALESCE(interrupt.value ->> 'child_thread_id', '') <> ''
             OR COALESCE(interrupt.value ->> 'via_call_id', '') <> ''
             OR COALESCE(interrupt.value ->> '_via_call_id', '') <> ''
             OR jsonb_typeof(interrupt.value -> 'available_actions') <> 'array'
             OR jsonb_array_length(interrupt.value -> 'available_actions') = 0
             OR NOT EXISTS (
                 SELECT 1
                 FROM jsonb_array_elements(submitted.value) AS decision(value)
                 WHERE decision.value ->> 'interrupt_id' = interrupt.value ->> 'interrupt_id'
                   AND (interrupt.value -> 'available_actions') ? (decision.value ->> 'action')
             )
      )
      AND (
          conversation.author_id = sqlc.arg(actor_user_id)::uuid
          OR question_author.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
      )
      AND (
          (
              sqlc.arg(continuation_kind)::text = 'adhoc'
              AND response_author.entity_name = 'dummy'
              AND sqlc.arg(application_id) = '00000000-0000-0000-0000-000000000000'::uuid
              AND sqlc.arg(application_version_id) = '00000000-0000-0000-0000-000000000000'::uuid
          )
          OR (
              sqlc.arg(continuation_kind)::text = 'application'
              AND response_author.entity_name = 'application'
              AND (response_author.entity_meta ->> 'project_id')::uuid = sqlc.arg(project_id)::uuid
              AND application_version.id IS NOT NULL
          )
      )
    FOR UPDATE OF response
), updated AS (
    UPDATE chat_message_group AS response
    SET meta = (response.meta - 'hitl_interrupt' - 'hitl_interrupts')
            || jsonb_build_object(
                'resolved_hitl_interrupt_ids',
                COALESCE(response.meta -> 'resolved_hitl_interrupt_ids', '[]'::jsonb)
                    || COALESCE(
                        (
                            SELECT jsonb_agg(decision.value ->> 'interrupt_id')
                            FROM jsonb_array_elements(resolved.decisions) AS decision(value)
                        ),
                        '[]'::jsonb
                    )
            ),
        is_streaming = TRUE,
        task_id = sqlc.arg(execution_id)::text,
        updated_at = (clock_timestamp() AT TIME ZONE 'UTC')
    FROM resolved
    WHERE response.id = resolved.id
    RETURNING response.id
)
SELECT updated.id AS response_message_group_id,
       updated.id AS response_message_id,
       resolved.previous_metadata_json, resolved.previous_task_id, resolved.agent_type
FROM updated JOIN resolved ON resolved.id = updated.id;

-- name: ResolveCurrentAuthorizationContinuation :one
SELECT conversation.id AS conversation_id,
       question.id AS question_id,
       response.author_participant_id AS target_participant_id,
       CASE response_author.entity_name
           WHEN 'application' THEN 'application'
           WHEN 'dummy' THEN 'adhoc'
       END::text AS continuation_kind,
       question_text.content::text AS user_input,
       COALESCE(response.meta ->> 'thread_id', '')::text AS thread_id,
       COALESCE(response.meta ->> 'execution_generation', '')::text AS execution_generation,
       (response.meta -> 'authorization_requests')::text AS authorization_requests_json
FROM chat_message_group AS response
JOIN chat_conversations AS conversation
  ON conversation.id = response.conversation_id
JOIN chat_message_group AS question
  ON question.id = response.reply_to_id
 AND question.conversation_id = conversation.id
JOIN chat_participants AS question_author
  ON question_author.id = question.author_participant_id
 AND question_author.entity_name = 'user'
JOIN chat_participants AS response_author
  ON response_author.id = response.author_participant_id
 AND response_author.entity_name IN ('application', 'dummy')
JOIN chat_participant_mapping AS actor_mapping
  ON actor_mapping.conversation_id = conversation.id
JOIN chat_participants AS actor_participant
  ON actor_participant.id = actor_mapping.participant_id
 AND actor_participant.entity_name = 'user'
 AND actor_participant.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
JOIN LATERAL (
    SELECT text_item.content
    FROM chat_message_items AS item
    JOIN chat_messages_text AS text_item ON text_item.id = item.id
    WHERE item.message_group_id = question.id
      AND item.item_type = 'text_message'
    ORDER BY item.order_index DESC, item.seq DESC
    LIMIT 1
) AS question_text ON TRUE
-- The pending set is materialized through a CASE, exactly as
-- ResolveCurrentContinuation / ResumeCurrentAgentHITL do for `pending_hitl`,
-- and for a reason those queries only imply. A sibling
-- `AND jsonb_typeof(...) = 'array'` is NOT a guard: PostgreSQL costs and
-- reorders the quals of an AND (order_qual_clauses), and on PostgreSQL 16 it
-- already evaluates the length test first — so a `meta.authorization_requests`
-- holding JSON null, a scalar or an object raises 22023 ("cannot get array
-- length of a scalar" / "of a non-array") and turns this deliberate REFUSAL,
-- which the caller answers 422, into a 500. The CASE cannot change any
-- admitted row: whenever the ELSE arm is taken the typeof qual beside it is
-- already false, and an empty array fails `BETWEEN 1 AND 16` anyway.
CROSS JOIN LATERAL (
    SELECT CASE
        WHEN jsonb_typeof(response.meta -> 'authorization_requests') = 'array'
            THEN response.meta -> 'authorization_requests'
        ELSE '[]'::jsonb
    END AS value
) AS pending_authorization
WHERE conversation.id = sqlc.arg(conversation_id)
  AND response.id = sqlc.arg(response_message_id)::uuid
  AND NOT response.is_streaming
  AND (
      conversation.author_id = sqlc.arg(actor_user_id)::uuid
      OR question_author.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
  )
  AND (
      response_author.entity_name = 'dummy'
      OR (
          response_author.entity_name = 'application'
          AND (response_author.entity_meta ->> 'project_id')::uuid = sqlc.arg(project_id)::uuid
      )
  )
  AND jsonb_typeof(response.meta -> 'authorization_requests') = 'array'
  AND jsonb_array_length(pending_authorization.value) BETWEEN 1 AND 16
  AND (
      sqlc.arg(authorization_request_id)::text = ''
      OR (
          jsonb_array_length(pending_authorization.value) = 1
          AND EXISTS (
              SELECT 1
              FROM jsonb_array_elements(pending_authorization.value) AS request(value)
              WHERE COALESCE(
                  NULLIF(request.value ->> 'interrupt_id', ''),
                  NULLIF(request.value ->> 'tool_run_id', ''),
                  request.value ->> 'tool_call_id'
              ) = sqlc.arg(authorization_request_id)::text
          )
      )
  )
  AND COALESCE(response.meta ->> 'thread_id', '') <> ''
  AND COALESCE(response.meta ->> 'execution_generation', '') <> '';

-- name: ResumeCurrentAgentAuthorization :one
WITH resolved AS MATERIALIZED (
    SELECT response.id, submitted.value AS decisions
    FROM chat_message_group AS response
    JOIN chat_conversations AS conversation
      ON conversation.id = response.conversation_id
    JOIN chat_message_group AS question
      ON question.id = response.reply_to_id
     AND question.conversation_id = conversation.id
    JOIN chat_participants AS question_author
      ON question_author.id = question.author_participant_id
     AND question_author.entity_name = 'user'
    JOIN chat_participants AS response_author
      ON response_author.id = response.author_participant_id
     AND response_author.id = sqlc.arg(target_participant_id)::uuid
    LEFT JOIN chat_participant_mapping AS application_mapping
      ON application_mapping.conversation_id = conversation.id
     AND application_mapping.participant_id = response_author.id
    LEFT JOIN application_versions AS application_version
      ON application_version.id = sqlc.arg(application_version_id)
     AND application_version.id = (application_mapping.entity_settings ->> 'version_id')::uuid
     AND application_version.application_id = sqlc.arg(application_id)
     AND application_version.application_id = (response_author.entity_meta ->> 'id')::uuid
    -- Same CASE, same reason as ResolveCurrentAuthorizationContinuation above,
    -- and the same shape `pending` already has in ResumeCurrentAgentHITL: the
    -- `jsonb_typeof` qual below is a rule, not a guard, and every array
    -- function here must read the materialized value instead of the raw key or
    -- a non-array `meta.authorization_requests` answers 500 where it must
    -- answer 422.
    CROSS JOIN LATERAL (
        SELECT CASE
            WHEN jsonb_typeof(response.meta -> 'authorization_requests') = 'array'
                THEN response.meta -> 'authorization_requests'
            ELSE '[]'::jsonb
        END AS value
    ) AS pending
    CROSS JOIN LATERAL (
        SELECT CASE
            WHEN jsonb_typeof(sqlc.arg(hitl_decisions)::jsonb) = 'array'
                THEN sqlc.arg(hitl_decisions)::jsonb
            ELSE '[]'::jsonb
        END AS value
    ) AS submitted
    WHERE conversation.id = sqlc.arg(conversation_id)
      AND response.id = sqlc.arg(response_message_id)::uuid
      AND question.id = sqlc.arg(question_id)::uuid
      AND NOT response.is_streaming
      AND response.meta ->> 'execution_generation' = sqlc.arg(execution_generation)::text
      AND response.meta ->> 'thread_id' = sqlc.arg(thread_id)::text
      AND jsonb_typeof(response.meta -> 'authorization_requests') = 'array'
      AND jsonb_array_length(pending.value) BETWEEN 1 AND 16
      AND jsonb_array_length(submitted.value) = jsonb_array_length(pending.value)
      AND (
          SELECT count(DISTINCT COALESCE(
              NULLIF(request.value ->> 'interrupt_id', ''),
              NULLIF(request.value ->> 'tool_run_id', ''),
              request.value ->> 'tool_call_id'
          ))
          FROM jsonb_array_elements(pending.value) AS request(value)
      ) = jsonb_array_length(pending.value)
      AND (
          SELECT count(DISTINCT decision.value ->> 'interrupt_id')
          FROM jsonb_array_elements(submitted.value) AS decision(value)
      ) = jsonb_array_length(submitted.value)
      AND NOT EXISTS (
          SELECT 1
          FROM jsonb_array_elements(submitted.value) AS decision(value)
          WHERE jsonb_typeof(decision.value) <> 'object'
             OR COALESCE(decision.value ->> 'interrupt_id', '') = ''
             OR COALESCE(decision.value ->> 'guardrail_type', '') <> 'mcp_auth'
             OR COALESCE(decision.value ->> 'action', '') NOT IN ('authorize', 'skip')
             OR COALESCE(decision.value ->> 'value', '') <> ''
      )
      AND NOT EXISTS (
          SELECT 1
          FROM jsonb_array_elements(pending.value) AS request(value)
          WHERE jsonb_typeof(request.value) <> 'object'
             OR COALESCE(
                 NULLIF(request.value ->> 'interrupt_id', ''),
                 NULLIF(request.value ->> 'tool_run_id', ''),
                 request.value ->> 'tool_call_id'
             ) = ''
             OR NOT EXISTS (
                 SELECT 1
                 FROM jsonb_array_elements(submitted.value) AS decision(value)
                 WHERE decision.value ->> 'interrupt_id' = COALESCE(
                     NULLIF(request.value ->> 'interrupt_id', ''),
                     NULLIF(request.value ->> 'tool_run_id', ''),
                     request.value ->> 'tool_call_id'
                 )
                   AND COALESCE(decision.value ->> 'tool_call_id', '') =
                       COALESCE(request.value ->> 'tool_call_id', '')
             )
      )
      AND (
          conversation.author_id = sqlc.arg(actor_user_id)::uuid
          OR question_author.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
      )
      AND (
          (
              sqlc.arg(continuation_kind)::text = 'adhoc'
              AND response_author.entity_name = 'dummy'
              AND sqlc.arg(application_id) = '00000000-0000-0000-0000-000000000000'::uuid
              AND sqlc.arg(application_version_id) = '00000000-0000-0000-0000-000000000000'::uuid
          )
          OR (
              sqlc.arg(continuation_kind)::text = 'application'
              AND response_author.entity_name = 'application'
              AND (response_author.entity_meta ->> 'project_id')::uuid = sqlc.arg(project_id)::uuid
              AND application_version.id IS NOT NULL
          )
      )
    FOR UPDATE OF response
), updated AS (
    UPDATE chat_message_group AS response
    SET meta = (response.meta - 'authorization_requests')
            || jsonb_build_object(
                'resolved_authorization_request_ids',
                COALESCE(response.meta -> 'resolved_authorization_request_ids', '[]'::jsonb)
                    || COALESCE(
                        (
                            SELECT jsonb_agg(decision.value ->> 'interrupt_id')
                            FROM jsonb_array_elements(resolved.decisions) AS decision(value)
                        ),
                        '[]'::jsonb
                    )
            ),
        is_streaming = TRUE,
        task_id = sqlc.arg(execution_id)::text,
        updated_at = (clock_timestamp() AT TIME ZONE 'UTC')
    FROM resolved
    WHERE response.id = resolved.id
    RETURNING response.id
)
SELECT updated.id AS response_message_group_id,
       updated.id AS response_message_id
FROM updated;

-- name: RewriteCurrentAgentQuestionText :one
--
-- Rewrite the text of a question that is being regenerated (issue 980), inside
-- the SAME admission transaction that resets its answer.
--
-- WHY IT IS A SEPARATE STATEMENT rather than another CTE on
-- `ResetCurrentAgentResponse`: the reset is what every regeneration performs
-- and this is what only an EDITED one performs. Folding an optional write into
-- the statement that owns the mandatory one would make the ordinary retry pay
-- for — and be refusable by — a clause it never uses.
--
-- The ownership gate is the reset's own, restated: the conversation must be
-- the one named, the question must be that conversation's, its author must be
-- a user, and the ACTOR must either own the conversation or be the question's
-- author. A caller that can regenerate a turn can rewrite the question it is
-- regenerating, and nothing else.
--
-- WHICH ITEM. `item_uuid` is the item the browser is editing. When it names
-- one, that item must belong to THIS question group — a uuid from another
-- message matches nothing and the caller is refused rather than silently
-- rewriting the wrong row. When it is the zero uuid ("the message carries no
-- stored item", the ordinary shape of a question the browser is still holding
-- from the send that created it), the group's FIRST text item is rewritten,
-- which is the one `ListMessages` renders as the question.
WITH resolved AS MATERIALIZED (
    SELECT question.id
    FROM chat_message_group AS question
    JOIN chat_conversations AS conversation
      ON conversation.id = question.conversation_id
    JOIN chat_participants AS question_author
      ON question_author.id = question.author_participant_id
     AND question_author.entity_name = 'user'
    WHERE conversation.id = sqlc.arg(conversation_id)
      AND question.id = sqlc.arg(question_id)::uuid
      AND (
          conversation.author_id = sqlc.arg(actor_user_id)::uuid
          OR question_author.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
      )
    FOR UPDATE OF question
), target AS (
    SELECT item.id
    FROM chat_message_items AS item
    JOIN resolved ON resolved.id = item.message_group_id
    WHERE item.item_type = 'text_message'
      AND (
          sqlc.arg(item_uuid)::uuid = '00000000-0000-0000-0000-000000000000'::uuid
          OR item.id = sqlc.arg(item_uuid)::uuid
      )
    ORDER BY item.order_index, item.seq
    LIMIT 1
), rewritten AS (
    UPDATE chat_messages_text AS text_item
    SET content = sqlc.arg(content)::text
    FROM target
    WHERE text_item.id = target.id
    RETURNING text_item.id
), stamped AS (
    UPDATE chat_message_group AS question
    SET updated_at = (clock_timestamp() AT TIME ZONE 'UTC')
    FROM resolved
    WHERE question.id = resolved.id
      AND (SELECT count(*) FROM rewritten) = 1
    RETURNING question.id
)
SELECT rewritten.id AS question_item_id
FROM rewritten;

-- name: ResetCurrentAgentResponse :one
WITH resolved AS MATERIALIZED (
    SELECT response.id
    FROM chat_message_group AS response
    JOIN chat_conversations AS conversation
      ON conversation.id = response.conversation_id
    JOIN chat_message_group AS question
      ON question.id = response.reply_to_id
     AND question.conversation_id = conversation.id
    JOIN chat_participants AS question_author
      ON question_author.id = question.author_participant_id
     AND question_author.entity_name = 'user'
    JOIN chat_participants AS response_author
      ON response_author.id = response.author_participant_id
     AND response_author.id = sqlc.arg(target_participant_id)::uuid
    LEFT JOIN chat_participant_mapping AS application_mapping
      ON application_mapping.conversation_id = conversation.id
     AND application_mapping.participant_id = response_author.id
    LEFT JOIN application_versions AS application_version
      ON application_version.id = sqlc.arg(application_version_id)
     AND application_version.id = (application_mapping.entity_settings ->> 'version_id')::uuid
     AND application_version.application_id = sqlc.arg(application_id)
     AND application_version.application_id = (response_author.entity_meta ->> 'id')::uuid
    WHERE conversation.id = sqlc.arg(conversation_id)
      AND response.id = sqlc.arg(response_message_id)::uuid
      AND question.id = sqlc.arg(question_id)::uuid
      AND NOT response.is_streaming
      AND (
          conversation.author_id = sqlc.arg(actor_user_id)::uuid
          OR question_author.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
      )
      AND (
          (
              sqlc.arg(regeneration_kind)::text = 'adhoc'
              AND response_author.entity_name = 'dummy'
              AND sqlc.arg(application_id) = '00000000-0000-0000-0000-000000000000'::uuid
              AND sqlc.arg(application_version_id) = '00000000-0000-0000-0000-000000000000'::uuid
          )
          OR (
              sqlc.arg(regeneration_kind)::text = 'application'
              AND response_author.entity_name = 'application'
              AND (response_author.entity_meta ->> 'project_id')::uuid = sqlc.arg(project_id)::uuid
              AND application_version.id IS NOT NULL
          )
      )
      AND NOT EXISTS (
          SELECT 1
          FROM chat_message_items AS unsupported_question_item
          WHERE unsupported_question_item.message_group_id = question.id
            -- See ResolveCurrentContinuation's question gate (#606): admission writes
            -- `attachment_message` items onto the question group, so excluding them here
            -- made every turn that carried a file unregeneratable.
            AND unsupported_question_item.item_type NOT IN ('text_message', 'context_message', 'attachment_message')
      )
      -- #1098: see ResolveCurrentRegeneration. A canvas is admitted here and
      -- kept below.
      AND NOT EXISTS (
          SELECT 1
          FROM chat_message_items AS unsupported_response_item
          WHERE unsupported_response_item.message_group_id = response.id
            AND unsupported_response_item.item_type NOT IN ('text_message', 'canvas_message')
      )
    FOR UPDATE OF response
), removed_trace AS (
    DELETE FROM chat_message_trace_step AS trace
    USING resolved
    WHERE trace.message_group_id = resolved.id
    RETURNING trace.id
), removed_items AS (
    -- A regeneration replaces the answer IN PLACE: there is no older answer
    -- version for the user to switch back to. So the text goes, but a canvas
    -- stays (#1098). A canvas holds what the user edited, and its
    -- chat_canvas_versions rows hold every saved edit. Deleting the item would
    -- delete that work. The kept canvas stays on this answer, where the
    -- conversation shows it and the canvas routes open it.
    DELETE FROM chat_message_items AS item
    USING resolved
    WHERE item.message_group_id = resolved.id
      AND item.item_type <> 'canvas_message'
    RETURNING item.id
), kept_canvases AS (
    -- Put the kept canvases first, at order 0..n-1. The new answer's text
    -- items then take order n and higher (InsertCurrentAgentTextItem uses the
    -- item count), so they come after the canvases and never share an order
    -- with one. CreateCanvas can leave a canvas at any order (it shifts older
    -- items by 100), so the old order is not kept.
    UPDATE chat_message_items AS item
    SET order_index = ranked.new_order_index
    FROM (
        SELECT canvas_item.id,
               (row_number() OVER (ORDER BY canvas_item.order_index, canvas_item.seq) - 1)::integer
                   AS new_order_index
        FROM chat_message_items AS canvas_item
        JOIN resolved ON resolved.id = canvas_item.message_group_id
        WHERE canvas_item.item_type = 'canvas_message'
    ) AS ranked
    WHERE item.id = ranked.id
    RETURNING item.id
), updated AS (
    UPDATE chat_message_group AS response
    SET meta = (
            response.meta
            - 'resolved_hitl_interrupt_ids'
            - 'resolved_authorization_request_ids'
            - 'authorization_requests'
            - 'hitl_interrupts'
            - 'hitl_interrupt'
            - 'invoked_skills'
            -- Desktop local-turn markers (ADR-0029 decision 5c): a cloud
            -- regeneration re-runs the answer in the cloud, so it is no longer
            -- the desktop's, its local work report or its recall stamp.
            -- memories_used is re-stamped by the new admission.
            - 'executed_by'
            - 'local_execution_id'
            - 'local_work'
            - 'hitl_exchanges'
            - 'memories_used'
            -- Cloud executor markers (ADR-0034 decision 7): the regenerated
            -- answer is a new cloud turn with its own epoch and commit.
            - 'workspace_epoch'
            - 'workspace_commit'
            -- Delegation notices and terminal failure markers (FU-359/FU-360):
            -- a regenerated answer starts a fresh turn without prior refusal
            -- notices or failure codes surviving from the replaced generation.
            - 'delegation_notices_v1'
            - 'is_error'
            - 'error'
            - 'error_code'
            - 'cap'
        ) || jsonb_build_object(
            'execution_generation', sqlc.arg(execution_generation)::text,
            -- The answer is rewritten in place, so a Stop before its first
            -- output must not read it as a fresh turn's empty answer and
            -- delete it with its (already answered) question (#1093):
            -- ProjectCurrentAgentStop keeps both while this names the
            -- generation it stops.
            'regeneration_execution_generation', sqlc.arg(execution_generation)::text
        ),
        is_streaming = TRUE,
        task_id = sqlc.arg(execution_id)::text,
        updated_at = (clock_timestamp() AT TIME ZONE 'UTC')
    FROM resolved
    WHERE response.id = resolved.id
      AND (SELECT count(*) FROM removed_trace) >= 0
      AND (SELECT count(*) FROM removed_items) >= 0
      AND (SELECT count(*) FROM kept_canvases) >= 0
    RETURNING response.id
)
SELECT updated.id AS response_message_group_id,
       updated.id AS response_message_id
FROM updated;

-- name: InsertCurrentApplicationTurn :one
WITH resolved AS MATERIALIZED (
    SELECT conversation.id AS conversation_id,
           author_participant.id AS author_participant_id,
           target_participant.id AS target_participant_id,
           target_mapping.id AS target_mapping_id,
           application_version.id AS local_version_id,
           application_version.soul AS target_soul,
           question_author.id AS question_author_participant_id,
           reused_question.id AS reused_question_group_id,
           reused_question.created_at AS reused_question_created_at
    FROM chat_conversations AS conversation
    JOIN chat_participant_mapping AS author_mapping
      ON author_mapping.conversation_id = conversation.id
    JOIN chat_participants AS author_participant
      ON author_participant.id = author_mapping.participant_id
     AND author_participant.entity_name = 'user'
     AND author_participant.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
    JOIN chat_participant_mapping AS target_mapping
      ON target_mapping.conversation_id = conversation.id
     AND target_mapping.participant_id = sqlc.arg(target_participant_id)::uuid
    JOIN chat_participants AS target_participant
      ON target_participant.id = target_mapping.participant_id
     AND target_participant.entity_name = 'application'
    -- LEFT, for the same reason and under the same guard as the LEFT JOIN in
    -- ResolveCurrentApplicationTurn: a PUBLISHED agent addressed from another
    -- project has its version row in the CATALOGUE project's schema, which this
    -- statement -- running in the conversation's schema -- cannot see. The WHERE
    -- below demands `application_version.id IS NOT NULL` for every same-project
    -- turn, so the ordinary path keeps the inner join's exact refusal, and it
    -- re-states the two identity comparisons the join was making for the
    -- cross-project branch, where there is no row to make them against.
    --
    -- Restating them is not belt-and-braces. The join is what stopped this
    -- INSERT writing a turn whose `application_id` / `application_version_id`
    -- disagreed with the participant it names; without the restatement the
    -- catalogue branch would take those two ids on trust from the caller.
    LEFT JOIN application_versions AS application_version
      ON application_version.id = sqlc.arg(application_version_id)
     AND application_version.id = (target_mapping.entity_settings ->> 'version_id')::uuid
     AND application_version.application_id = sqlc.arg(application_id)
     AND application_version.application_id = (target_participant.entity_meta ->> 'id')::uuid
    -- ADR-0050 decision 7d (issue 1611): an agent-to-agent turn's question
    -- is the handing agent's message, authored by that agent of the
    -- conversation. NULL: the person asks, as before.
    LEFT JOIN chat_participant_mapping AS question_author_mapping
      ON question_author_mapping.conversation_id = conversation.id
     AND question_author_mapping.participant_id = sqlc.narg(question_author_participant_id)::uuid
    LEFT JOIN chat_participants AS question_author
      ON question_author.id = question_author_mapping.participant_id
     AND question_author.entity_name = 'application'
    -- ADR-0050 decision 7c: a second agent addressed by the same message
    -- answers the person's own question; no new question is written.
    LEFT JOIN chat_message_group AS reused_question
      ON reused_question.conversation_id = conversation.id
     AND reused_question.id = sqlc.narg(reply_to_question_id)::uuid
     AND reused_question.author_participant_id = author_participant.id
    WHERE conversation.id = sqlc.arg(conversation_id)
      AND (sqlc.narg(question_author_participant_id)::uuid IS NULL OR question_author.id IS NOT NULL)
      AND (sqlc.narg(reply_to_question_id)::uuid IS NULL OR reused_question.id IS NOT NULL)
      AND (
          (
              (target_participant.entity_meta ->> 'project_id')::uuid = sqlc.arg(project_id)::uuid
              AND application_version.id IS NOT NULL
          )
          OR (
              (target_participant.entity_meta ->> 'project_id')::uuid <> sqlc.arg(project_id)::uuid
              AND (target_participant.entity_meta ->> 'project_id')::uuid
                  = sqlc.arg(catalogue_project_id)::uuid
              AND (target_mapping.entity_settings ->> 'version_id')::uuid
                  = sqlc.arg(application_version_id)::uuid
              AND (target_participant.entity_meta ->> 'id')::uuid
                  = sqlc.arg(application_id)::uuid
          )
      )
      AND jsonb_typeof(COALESCE(conversation.meta -> 'internal_tools', '[]'::jsonb)) = 'array'
      AND NOT EXISTS (
          SELECT 1
          FROM jsonb_array_elements(
              CASE
                  WHEN jsonb_typeof(COALESCE(conversation.meta -> 'internal_tools', '[]'::jsonb)) = 'array'
                  THEN COALESCE(conversation.meta -> 'internal_tools', '[]'::jsonb)
                  ELSE '[]'::jsonb
              END
          ) AS internal_tool(value)
          WHERE jsonb_typeof(internal_tool.value) <> 'string'
             OR internal_tool.value #>> '{}' NOT IN (
                 -- The platform's authorable internal-tool catalogue (the agent
                 -- form's own list plus ask_user). Admission means "the product
                 -- can do this": the Python worker serves the whole set and the
                 -- native runtime skips what it lacks with a logged
                 -- agent_internal_tool_skipped — so a form toggle can no longer
                 -- make the resolver return zero rows and every send answer 422.
                 'ask_user', 'attachments', 'data_analysis', 'image_generation',
                 'internal_mcp', 'lazy_tools_mode', 'planner', 'project_context_builder',
                 'pyodide', 'skills_builder', 'subagents', 'swarm', 'web_search'
             )
      )
      -- Admitted by the same rule as the conversation's own list: `internal_mcp`
      -- is dropped from the snapshot by the freeze
      -- (normalizeCurrentAgentRuntimeProfile), not refused here, or every agent the
      -- previous create form seeded it into stops answering. See the fuller note on
      -- ResolveCurrentApplicationTurn's copy of this clause.
      --
      -- On the cross-project branch `application_version` is NULL, so both
      -- clauses below are vacuously true. That is not a hole: the same list is
      -- applied to the CATALOGUE version's own `meta.internal_tools` by
      -- currentCatalogueVersionAdmissible
      -- (internal/infra/db/repos/agent_start.go), which reads the row out of the
      -- schema it actually lives in, and a turn that fails it never reaches this
      -- INSERT.
      AND jsonb_typeof(COALESCE(application_version.meta::jsonb -> 'internal_tools', '[]'::jsonb)) = 'array'
      AND NOT EXISTS (
          SELECT 1
          FROM jsonb_array_elements(
              CASE
                  WHEN jsonb_typeof(COALESCE(application_version.meta::jsonb -> 'internal_tools', '[]'::jsonb)) = 'array'
                  THEN COALESCE(application_version.meta::jsonb -> 'internal_tools', '[]'::jsonb)
                  ELSE '[]'::jsonb
              END
          ) AS admitted_internal_tool(value)
          WHERE jsonb_typeof(admitted_internal_tool.value) <> 'string'
             OR admitted_internal_tool.value #>> '{}' NOT IN (
                 -- The platform's authorable internal-tool catalogue (the agent
                 -- form's own list plus ask_user). Admission means "the product
                 -- can do this": the Python worker serves the whole set and the
                 -- native runtime skips what it lacks with a logged
                 -- agent_internal_tool_skipped — so a form toggle can no longer
                 -- make the resolver return zero rows and every send answer 422.
                 'ask_user', 'attachments', 'data_analysis', 'image_generation',
                 'internal_mcp', 'lazy_tools_mode', 'planner', 'project_context_builder',
                 'pyodide', 'skills_builder', 'subagents', 'swarm', 'web_search'
             )
      )
      AND COALESCE(
          conversation.meta #>> '{context_analytics,last_summarization,summary_content}',
          ''
      ) = ''
      -- #946: the project_context ADMISSION GATE that used to live here is gone.
      -- It read NOT EXISTS (SELECT 1 FROM configuration WHERE type = 'project_context'
      -- AND enabled AND content <> ''), so a project whose Settings > Project Context
      -- was enabled and non-empty resolved ZERO rows here and every send in it answered
      -- 422 unsupported_agent_execution — including the send that would have edited the
      -- context back off. It existed only because project-context INJECTION was
      -- unimplemented, and failing closed was preferred to running a turn that silently
      -- ignored the project's context. Injection now exists: the start path reads the
      -- row (internal/infra/db/repos.ProjectContextRepo) and splices its content onto
      -- the turn's instructions field — the same field memory recall rides
      -- (internal/application/agentexecution/projectcontext.go) — so the gate has
      -- nothing left to protect and is a refusal with no cause.
      --
      -- #3535: the same invalid-toolkit rule as ResolveCurrentApplicationTurn
      -- (a toolkit participant no longer refuses the turn, and neither does one
      -- whose toolkit was deleted, #4081; one that names no toolkit of this
      -- project does).
      AND NOT EXISTS (
          SELECT 1
          FROM chat_participant_mapping AS invalid_toolkit_mapping
          JOIN chat_participants AS invalid_toolkit_participant
            ON invalid_toolkit_participant.id = invalid_toolkit_mapping.participant_id
           AND invalid_toolkit_participant.entity_name = 'toolkit'
          LEFT JOIN elitea_tools AS invalid_toolkit
            ON invalid_toolkit.id::text = invalid_toolkit_participant.entity_meta ->> 'id'
          WHERE invalid_toolkit_mapping.conversation_id = conversation.id
            AND (
                invalid_toolkit_participant.entity_meta ->> 'project_id'
                    IS DISTINCT FROM (sqlc.arg(project_id)::uuid)::text
                OR COALESCE(invalid_toolkit_participant.entity_meta ->> 'id', '') !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                OR invalid_toolkit.type = 'application'
            )
      )
      AND NOT EXISTS (
          SELECT 1
          FROM chat_message_group AS pending_response
          WHERE pending_response.conversation_id = conversation.id
            AND pending_response.is_streaming
            AND NOT EXISTS (
                SELECT 1
                FROM chat_message_group AS newer_response
                WHERE newer_response.conversation_id = pending_response.conversation_id
                  AND newer_response.reply_to_id IS NOT NULL
                  AND (
                      newer_response.created_at > pending_response.created_at
                      OR (
                          newer_response.created_at = pending_response.created_at
                          AND newer_response.seq > pending_response.seq
                      )
                  )
            )
      )
      AND NOT EXISTS (
          SELECT 1
          FROM chat_message_group AS historical_group
          JOIN chat_message_items AS historical_item
            ON historical_item.message_group_id = historical_group.id
          WHERE historical_group.conversation_id = conversation.id
            AND (
                -- See ResolveCurrentApplicationTurn's gate for why
                -- `attachment_message` is absent here (#606): admission writes
                -- those items now, so gating on them refused every turn after
                -- the one that carried a file. Nor is `canvas_message`: the
                -- resolver projects a canvas into the history it hands the
                -- model, so a canvas no longer ends the conversation.
                historical_item.item_type = 'context_message'
            )
      )
), persona_refresh AS (
    -- ADR-0050 decision 7a: the agent's persona snapshot in this
    -- conversation, from the soul of the version this turn runs, so a new
    -- release's name, pronouns and role show from its first answer. Only for
    -- a same-project version: a catalogue version's row is not visible here
    -- and the stored snapshot is kept.
    -- chat_persona_of is tenant/0162's, shared with its backfill.
    UPDATE chat_participant_mapping AS mapping
    SET persona = chat_persona_of(resolved.target_soul)
    FROM resolved
    WHERE mapping.id = resolved.target_mapping_id
      AND resolved.local_version_id IS NOT NULL
      AND mapping.persona IS DISTINCT FROM chat_persona_of(resolved.target_soul)
), question_group AS (
    INSERT INTO chat_message_group (
        id, author_participant_id, conversation_id, sent_to_id, meta,
        is_streaming,
        created_at,
        addressed_to, visibility, cause
    )
    SELECT sqlc.arg(question_id)::uuid,
           COALESCE(resolved.question_author_participant_id, resolved.author_participant_id),
           resolved.conversation_id,
           resolved.target_participant_id,
           sqlc.arg(question_meta)::jsonb,
           FALSE,
           (clock_timestamp() AT TIME ZONE 'UTC'),
           -- Empty: the trigger (tenant/0162) derives it from sent_to_id.
           COALESCE(sqlc.arg(question_addressed_to)::uuid[], '{}'::uuid[]),
           COALESCE(sqlc.narg(question_visibility)::text, 'all'),
           -- NULL: the trigger derives it from the author.
           sqlc.narg(question_cause)::text
    FROM resolved
    WHERE resolved.reused_question_group_id IS NULL
    RETURNING id, conversation_id, sent_to_id, created_at
), question_ref AS (
    SELECT question_group.id, question_group.conversation_id, question_group.created_at
    FROM question_group
    UNION ALL
    SELECT resolved.reused_question_group_id, resolved.conversation_id, resolved.reused_question_created_at
    FROM resolved
    WHERE resolved.reused_question_group_id IS NOT NULL
), question_item AS (
    INSERT INTO chat_message_items (
        id, item_type, order_index, meta, message_group_id, created_at
    )
    SELECT sqlc.arg(question_item_id)::uuid,
           'text_message',
           0,
           '{}'::jsonb,
           question_group.id,
           now() AT TIME ZONE 'UTC'
    FROM question_group
    RETURNING id
), question_text AS (
    INSERT INTO chat_messages_text (id, content)
    SELECT question_item.id, sqlc.arg(user_input)::text
    FROM question_item
), response_group AS (
    INSERT INTO chat_message_group (
        id, author_participant_id, conversation_id, reply_to_id, meta,
        is_streaming, created_at, task_id,
        addressed_to, visibility, cause
    )
    SELECT sqlc.arg(response_message_id)::uuid,
           resolved.target_participant_id,
           question_ref.conversation_id,
           question_ref.id,
           jsonb_build_object(
               'execution_generation',
               sqlc.arg(execution_generation)::text,
               -- #1944: whether this turn wrote the question (it did not when
               -- it answers a question an earlier turn already wrote).
               -- ResolveCurrentRegeneration reads it; the heuristic there is
               -- only for an answer from before this flag.
               'question_own',
               resolved.reused_question_group_id IS NULL
           ),
           TRUE,
           -- Strictly after its question, and NEVER in the future (#1082).
           -- The old `+ interval '1 second'` let a follow-up question that
           -- arrived within a second sort before this answer, and hid the
           -- answer from the next turn's `created_at < now` history window.
           GREATEST(
               clock_timestamp() AT TIME ZONE 'UTC',
               question_ref.created_at + interval '1 microsecond'
           ),
           sqlc.arg(execution_id)::text,
           -- ADR-0050 decision 7d: the answer to an agent-to-agent question
           -- is side talk, addressed back to the agent that asked.
           CASE WHEN resolved.question_author_participant_id IS NOT NULL
                THEN ARRAY[resolved.question_author_participant_id]::uuid[]
                ELSE '{}'::uuid[] END,
           COALESCE(sqlc.narg(question_visibility)::text, 'all'),
           sqlc.narg(question_cause)::text
    FROM question_ref
    CROSS JOIN resolved
    RETURNING id, reply_to_id
)
SELECT response_group.id AS response_message_group_id,
       response_group.id AS response_message_id,
       response_group.reply_to_id AS question_message_group_id
FROM response_group;

-- name: LockCurrentAgentResponseForTerminal :one
SELECT message_group.id
FROM chat_message_group AS message_group
JOIN chat_conversations AS conversation
  ON conversation.id = message_group.conversation_id
WHERE message_group.id::text = sqlc.arg(message_id)::text
  AND conversation.id::text = sqlc.arg(conversation_id)::text
  AND message_group.task_id = sqlc.arg(execution_id)::text
  AND message_group.meta ->> 'execution_generation'
      = sqlc.arg(execution_generation)::text
FOR UPDATE OF message_group;

-- name: InsertCurrentAgentTextItem :one
INSERT INTO chat_message_items (
    id, item_type, order_index, meta, message_group_id, created_at
)
SELECT gen_random_uuid(),
       'text_message',
       count(*),
       '{}'::jsonb,
       sqlc.arg(message_group_id)::uuid,
       now() AT TIME ZONE 'UTC'
FROM chat_message_items
WHERE message_group_id = sqlc.arg(message_group_id)::uuid
RETURNING id;

-- name: InsertCurrentAgentTextContent :exec
INSERT INTO chat_messages_text (id, content)
VALUES (sqlc.arg(item_id)::uuid, sqlc.arg(content)::text);

-- name: DeleteCurrentAgentProvisionalText :exec
DELETE FROM chat_message_items
WHERE message_group_id = sqlc.arg(message_group_id)::uuid
  AND item_type = 'text_message'
  AND (
      sqlc.arg(replace_pipeline_provisional)::boolean
      OR (
          meta ->> 'runtime_stream_execution_id' = sqlc.arg(execution_id)::text
          AND meta ->> 'runtime_stream_generation' = sqlc.arg(generation)::bigint::text
      )
  )
  AND meta -> 'runtime_stream_provisional' = 'true'::jsonb;

-- name: GetCurrentAgentInvokedSkills :one
SELECT COALESCE(meta -> 'invoked_skills', '[]'::jsonb)::text AS invoked_skills
FROM chat_message_group
WHERE id = sqlc.arg(message_group_id)::uuid;

-- name: FinalizeCurrentAgentFullMessage :execrows
UPDATE chat_message_group
SET is_streaming = FALSE,
    meta = (meta - 'hitl_interrupt' - 'hitl_interrupts' - 'authorization_requests' - 'output_limit_reached' - 'pipeline_static_v1' - 'pipeline_static_tools_v1' - 'grounding')
        || jsonb_build_object(
            'thread_id', sqlc.arg(thread_id)::text,
            'references', sqlc.arg(references_json)::jsonb,
            'is_error', FALSE,
            'error', '',
            'invoked_skills', sqlc.arg(invoked_skills)::jsonb
        )
        || CASE
            WHEN sqlc.arg(output_limit_reached)::boolean
            THEN jsonb_build_object(
                'output_limit_reached', TRUE,
                'output_limit_sequence',
                CASE
                    WHEN COALESCE(meta ->> 'output_limit_sequence', '') ~ '^[0-9]+$'
                    THEN (meta ->> 'output_limit_sequence')::bigint + 1
                    ELSE 1
                END
            )
            ELSE '{}'::jsonb
        END
        || CASE WHEN jsonb_typeof(sqlc.arg(pipeline_static_proof)::jsonb) = 'object'
            THEN jsonb_build_object('pipeline_static_v1', sqlc.arg(pipeline_static_proof)::jsonb)
            ELSE '{}'::jsonb END
        || CASE WHEN jsonb_typeof(sqlc.arg(pipeline_static_tools)::jsonb) = 'object'
            THEN jsonb_build_object('pipeline_static_tools_v1', sqlc.arg(pipeline_static_tools)::jsonb)
            ELSE '{}'::jsonb END
        || CASE WHEN jsonb_typeof(sqlc.arg(skipped_capabilities)::jsonb) = 'object'
            THEN jsonb_build_object('skipped_capabilities', sqlc.arg(skipped_capabilities)::jsonb)
            ELSE '{}'::jsonb END
        || CASE WHEN jsonb_typeof(sqlc.arg(grounding)::jsonb) = 'object'
            THEN jsonb_build_object('grounding', sqlc.arg(grounding)::jsonb)
            ELSE '{}'::jsonb END,
    updated_at = (clock_timestamp() AT TIME ZONE 'UTC')
WHERE id = sqlc.arg(message_group_id)::uuid;

-- name: FinalizeCurrentAgentHITLPause :execrows
UPDATE chat_message_group
SET is_streaming = FALSE,
    meta = (meta - 'hitl_interrupts' - 'authorization_requests')
        || jsonb_build_object(
            'thread_id', sqlc.arg(thread_id)::text,
            'hitl_interrupt', sqlc.arg(hitl_interrupt)::jsonb,
            'hitl_interrupts', sqlc.arg(hitl_interrupts)::jsonb,
            'is_error', FALSE,
            'error', '',
            'invoked_skills', sqlc.arg(invoked_skills)::jsonb
        )
        || CASE WHEN jsonb_typeof(sqlc.arg(skipped_capabilities)::jsonb) = 'object'
            THEN jsonb_build_object('skipped_capabilities', sqlc.arg(skipped_capabilities)::jsonb)
            ELSE '{}'::jsonb END,
    updated_at = (clock_timestamp() AT TIME ZONE 'UTC')
WHERE id = sqlc.arg(message_group_id)::uuid;

-- name: FinalizeCurrentAgentAuthorizationPause :execrows
UPDATE chat_message_group
SET is_streaming = FALSE,
    meta = (meta - 'hitl_interrupt' - 'hitl_interrupts')
        || jsonb_build_object(
            'thread_id', sqlc.arg(thread_id)::text,
            'authorization_requests', sqlc.arg(authorization_requests)::jsonb,
            'is_error', FALSE,
            'error', '',
            'invoked_skills', sqlc.arg(invoked_skills)::jsonb
        )
        || CASE WHEN jsonb_typeof(sqlc.arg(skipped_capabilities)::jsonb) = 'object'
            THEN jsonb_build_object('skipped_capabilities', sqlc.arg(skipped_capabilities)::jsonb)
            ELSE '{}'::jsonb END,
    updated_at = (clock_timestamp() AT TIME ZONE 'UTC')
WHERE id = sqlc.arg(message_group_id)::uuid;

-- name: InsertCurrentAdhocTurn :one
WITH resolved AS MATERIALIZED (
    SELECT conversation.id AS conversation_id,
           author_participant.id AS author_participant_id,
           target_participant.id AS target_participant_id
    FROM chat_conversations AS conversation
    JOIN chat_participant_mapping AS author_mapping
      ON author_mapping.conversation_id = conversation.id
    JOIN chat_participants AS author_participant
      ON author_participant.id = author_mapping.participant_id
     AND author_participant.entity_name = 'user'
     AND author_participant.entity_meta ->> 'id' = sqlc.arg(actor_user_id)::uuid::text
    JOIN chat_participant_mapping AS target_mapping
      ON target_mapping.conversation_id = conversation.id
     AND target_mapping.participant_id = sqlc.arg(target_participant_id)::uuid
    JOIN chat_participants AS target_participant
      ON target_participant.id = target_mapping.participant_id
     AND target_participant.entity_name = 'dummy'
    WHERE conversation.id = sqlc.arg(conversation_id)
      AND jsonb_typeof(COALESCE(conversation.meta -> 'internal_tools', '[]'::jsonb)) = 'array'
      AND NOT EXISTS (
          SELECT 1
          FROM jsonb_array_elements(
              CASE
                  WHEN jsonb_typeof(COALESCE(conversation.meta -> 'internal_tools', '[]'::jsonb)) = 'array'
                  THEN COALESCE(conversation.meta -> 'internal_tools', '[]'::jsonb)
                  ELSE '[]'::jsonb
              END
          ) AS internal_tool(value)
          WHERE jsonb_typeof(internal_tool.value) <> 'string'
             OR internal_tool.value #>> '{}' NOT IN (
                 -- The platform's authorable internal-tool catalogue (the agent
                 -- form's own list plus ask_user). Admission means "the product
                 -- can do this": the Python worker serves the whole set and the
                 -- native runtime skips what it lacks with a logged
                 -- agent_internal_tool_skipped — so a form toggle can no longer
                 -- make the resolver return zero rows and every send answer 422.
                 'ask_user', 'attachments', 'data_analysis', 'image_generation',
                 'internal_mcp', 'lazy_tools_mode', 'planner', 'project_context_builder',
                 'pyodide', 'skills_builder', 'subagents', 'swarm', 'web_search'
             )
      )
      AND COALESCE(
          conversation.meta #>> '{context_analytics,last_summarization,summary_content}',
          ''
      ) = ''
      -- #946: the project_context ADMISSION GATE that used to live here is gone.
      -- It read NOT EXISTS (SELECT 1 FROM configuration WHERE type = 'project_context'
      -- AND enabled AND content <> ''), so a project whose Settings > Project Context
      -- was enabled and non-empty resolved ZERO rows here and every send in it answered
      -- 422 unsupported_agent_execution — including the send that would have edited the
      -- context back off. It existed only because project-context INJECTION was
      -- unimplemented, and failing closed was preferred to running a turn that silently
      -- ignored the project's context. Injection now exists: the start path reads the
      -- row (internal/infra/db/repos.ProjectContextRepo) and splices its content onto
      -- the turn's instructions field — the same field memory recall rides
      -- (internal/application/agentexecution/projectcontext.go) — so the gate has
      -- nothing left to protect and is a refusal with no cause.
      AND NOT EXISTS (
          SELECT 1
          FROM chat_participant_mapping AS unsupported_mapping
          JOIN chat_participants AS unsupported_participant
            ON unsupported_participant.id = unsupported_mapping.participant_id
          WHERE unsupported_mapping.conversation_id = conversation.id
            AND unsupported_participant.entity_name NOT IN ('user', 'dummy', 'toolkit', 'application')
      )
      AND NOT EXISTS (
          SELECT 1
          FROM chat_participant_mapping AS invalid_toolkit_mapping
          JOIN chat_participants AS invalid_toolkit_participant
            ON invalid_toolkit_participant.id = invalid_toolkit_mapping.participant_id
           AND invalid_toolkit_participant.entity_name = 'toolkit'
          LEFT JOIN elitea_tools AS invalid_toolkit
            ON invalid_toolkit.id::text = invalid_toolkit_participant.entity_meta ->> 'id'
          WHERE invalid_toolkit_mapping.conversation_id = conversation.id
            AND (
                invalid_toolkit_participant.entity_meta ->> 'project_id'
                    IS DISTINCT FROM (sqlc.arg(project_id)::uuid)::text
                OR COALESCE(invalid_toolkit_participant.entity_meta ->> 'id', '') !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                OR invalid_toolkit.type = 'application'
            )
      )
      AND NOT EXISTS (
          SELECT 1
          FROM chat_participant_mapping AS invalid_application_mapping
          JOIN chat_participants AS invalid_application_participant
            ON invalid_application_participant.id = invalid_application_mapping.participant_id
           AND invalid_application_participant.entity_name = 'application'
          LEFT JOIN application_versions AS invalid_application_version
            ON invalid_application_version.application_id::text
                = invalid_application_participant.entity_meta ->> 'id'
           AND invalid_application_version.id::text
                = invalid_application_mapping.entity_settings ->> 'version_id'
          WHERE invalid_application_mapping.conversation_id = conversation.id
            AND (
                invalid_application_participant.entity_meta ->> 'project_id'
                    IS DISTINCT FROM (sqlc.arg(project_id)::uuid)::text
                OR COALESCE(invalid_application_participant.meta ->> 'name', '') = ''
                OR invalid_application_version.id IS NULL
                OR jsonb_typeof(COALESCE(invalid_application_version.meta -> 'internal_tools', '[]'::jsonb)) <> 'array'
                -- The CASE repeats the type test the disjunct above already made, and
                -- it is not redundant: PostgreSQL does not promise the terms of an OR
                -- are evaluated in written order, so a `meta.internal_tools` that is
                -- JSON null, a string, a number or an object can reach
                -- `jsonb_array_elements` and raise 22023 "cannot extract elements from
                -- a scalar" — turning this deliberate participant REFUSAL (a 422
                -- classification) into a 500. The ELSE arm cannot change the answer:
                -- whenever it is taken the preceding disjunct is already true, so the
                -- participant stays invalid. Same guard shape as the positive clauses
                -- in ResolveCurrentApplicationTurn / ResolveCurrentAdhocTurn.
                OR EXISTS (
                    SELECT 1
                    FROM jsonb_array_elements(
                        CASE
                            WHEN jsonb_typeof(COALESCE(invalid_application_version.meta -> 'internal_tools', '[]'::jsonb)) = 'array'
                            THEN COALESCE(invalid_application_version.meta -> 'internal_tools', '[]'::jsonb)
                            ELSE '[]'::jsonb
                        END
                    ) AS invalid_admitted_internal_tool(value)
                    WHERE jsonb_typeof(invalid_admitted_internal_tool.value) <> 'string'
                       OR invalid_admitted_internal_tool.value #>> '{}' NOT IN (
                 -- The platform's authorable internal-tool catalogue (the agent
                 -- form's own list plus ask_user). Admission means "the product
                 -- can do this": the Python worker serves the whole set and the
                 -- native runtime skips what it lacks with a logged
                 -- agent_internal_tool_skipped — so a form toggle can no longer
                 -- make the resolver return zero rows and every send answer 422.
                 'ask_user', 'attachments', 'data_analysis', 'image_generation',
                 'internal_mcp', 'lazy_tools_mode', 'planner', 'project_context_builder',
                 'pyodide', 'skills_builder', 'subagents', 'swarm', 'web_search'
             )
                )
            )
      )
      AND NOT EXISTS (
          SELECT 1
          FROM chat_message_group AS pending_response
          WHERE pending_response.conversation_id = conversation.id
            AND pending_response.is_streaming
            AND NOT EXISTS (
                SELECT 1
                FROM chat_message_group AS newer_response
                WHERE newer_response.conversation_id = pending_response.conversation_id
                  AND newer_response.reply_to_id IS NOT NULL
                  AND (
                      newer_response.created_at > pending_response.created_at
                      OR (
                          newer_response.created_at = pending_response.created_at
                          AND newer_response.seq > pending_response.seq
                      )
                  )
            )
      )
      AND NOT EXISTS (
          SELECT 1
          FROM chat_message_group AS historical_group
          JOIN chat_message_items AS historical_item
            ON historical_item.message_group_id = historical_group.id
          WHERE historical_group.conversation_id = conversation.id
            AND (
                -- See ResolveCurrentApplicationTurn's gate for why
                -- `attachment_message` is absent here (#606): admission writes
                -- those items now, so gating on them refused every turn after
                -- the one that carried a file. Nor is `canvas_message`: the
                -- resolver projects a canvas into the history it hands the
                -- model, so a canvas no longer ends the conversation.
                (
                    historical_item.item_type = 'context_message'
                    AND NOT EXISTS (
                        SELECT 1
                        FROM chat_messages_context AS historical_context
                        WHERE historical_context.id = historical_item.id
                          AND historical_context.context_type = 'support_assistant_context'
                          AND jsonb_typeof(historical_context.context_data) = 'object'
                          AND historical_context.context_data ->> 'user_id'
                              = sqlc.arg(actor_user_id)::uuid::text
                          AND historical_context.context_data ->> 'project_id'
                              = sqlc.arg(project_id)::uuid::text
                          AND historical_context.context_data - 'user_id' - 'project_id' = '{}'::jsonb
                    )
                )
            )
      )
), question_group AS (
    INSERT INTO chat_message_group (
        id, author_participant_id, conversation_id, sent_to_id, meta,
        is_streaming,
        created_at
    )
    SELECT sqlc.arg(question_id)::uuid,
           resolved.author_participant_id,
           resolved.conversation_id,
           resolved.target_participant_id,
           sqlc.arg(question_meta)::jsonb,
           FALSE,
           (clock_timestamp() AT TIME ZONE 'UTC')
    FROM resolved
    RETURNING id, conversation_id, sent_to_id, created_at
), question_item AS (
    INSERT INTO chat_message_items (
        id, item_type, order_index, meta, message_group_id, created_at
    )
    SELECT sqlc.arg(question_item_id)::uuid,
           'text_message',
           0,
           '{}'::jsonb,
           question_group.id,
           now() AT TIME ZONE 'UTC'
    FROM question_group
    RETURNING id
), question_text AS (
    INSERT INTO chat_messages_text (id, content)
    SELECT question_item.id, sqlc.arg(user_input)::text
    FROM question_item
), response_group AS (
    INSERT INTO chat_message_group (
        id, author_participant_id, conversation_id, reply_to_id, meta,
        is_streaming, created_at, task_id
    )
    SELECT sqlc.arg(response_message_id)::uuid,
           question_group.sent_to_id,
           question_group.conversation_id,
           question_group.id,
           jsonb_build_object(
               'execution_generation',
               sqlc.arg(execution_generation)::text,
               -- #1944: this turn wrote its question.
               'question_own',
               TRUE
           ),
           TRUE,
           -- Strictly after its question, and NEVER in the future (#1082).
           -- The old `+ interval '1 second'` let a follow-up question that
           -- arrived within a second sort before this answer, and hid the
           -- answer from the next turn's `created_at < now` history window.
           GREATEST(
               clock_timestamp() AT TIME ZONE 'UTC',
               question_group.created_at + interval '1 microsecond'
           ),
           sqlc.arg(execution_id)::text
    FROM question_group
    RETURNING id, reply_to_id
)
SELECT response_group.id AS response_message_group_id,
       response_group.id AS response_message_id,
       response_group.reply_to_id AS question_message_group_id
FROM response_group;

-- name: InsertCurrentAgentAttachmentItem :exec
-- #606: one uploaded chat attachment, as an `attachment_message` item on the
-- QUESTION group plus its 1:1 payload row.
--
-- Both rows in ONE statement, via a data-modifying CTE, rather than two calls:
-- chat_messages_attachment's primary key IS the item's id (0127 shares the
-- key so the discriminator and the payload cannot disagree), so the payload
-- insert must see the id the item insert generated. Doing it in one statement
-- also means there is no window in which an `attachment_message` item exists
-- with no payload — the shape ListMessageGroups treats as "no attachment row"
-- and renders as nothing.
--
-- order_index is supplied, not computed with count(*) the way
-- InsertCurrentAgentTextItem does it: these items are written inside the
-- admission transaction immediately after the question item, so the caller
-- already knows the sequence (1, 2, ... — the question's text item holds 0,
-- matching the legacy enumerate(attachments_info, start=1) at
-- rpc/chat_all.py:303). A count(*) here would additionally re-read a table it
-- is writing to, per attachment.
--
-- `content` is cast to json, NOT jsonb: 0127 records why the deployed column
-- is json (a shared table the legacy runtime also reads/writes, where jsonb's
-- key reordering and whitespace normalisation would change the stored bytes).
WITH item AS (
    INSERT INTO chat_message_items (
        id, item_type, order_index, meta, message_group_id, created_at
    )
    VALUES (
        sqlc.arg(item_id)::uuid,
        'attachment_message',
        sqlc.arg(order_index)::integer,
        '{}'::jsonb,
        sqlc.arg(message_group_id)::uuid,
        now() AT TIME ZONE 'UTC'
    )
    RETURNING id
)
INSERT INTO chat_messages_attachment (id, name, bucket, attachment_type, content)
SELECT item.id,
       sqlc.arg(name)::text,
       sqlc.arg(bucket)::text,
       sqlc.arg(attachment_type)::text,
       sqlc.arg(content)::json
FROM item;

-- name: UpdateCurrentAgentAttachmentContent :execrows
-- #607: persist the text the worker extracted from ONE of this turn's
-- attachments, so a LATER turn sees the file's contents and not just its name.
--
-- The legacy runtime never needed this statement. It extracts at
-- message-persist time and appends the text to the item it has in hand, in the
-- same process and the same session (rpc/chat_all.py:344-377, with
-- flag_modified(item, "content") at :376 because the column is `json`). Here
-- the reader is the worker and the writer is elitea-main, so the text comes
-- back across a protocol (AgentExecutionResultV1.attachment_contents) and lands
-- here, on the terminal path elitea-main already owns.
--
-- MATCHED ON item.id, NOT ON (bucket, name). Attaching the same file twice in
-- one conversation is an ordinary thing to do and produces two rows with
-- identical bucket and name; a (bucket, name) match would write one file's text
-- onto the other's row. `chat_message_items.uuid` is UNIQUE (0123), so this
-- addresses at most one row.
--
-- SCOPED IN SQL, NOT IN GO, AND THAT IS THE POINT. `item_id` arrives from a
-- worker process over gRPC. Trusting it would let any worker holding a valid
-- claim overwrite the content of ANY attachment row in the project by naming its
-- id -- another user's conversation included -- and the Go side has no cheap way
-- to prove otherwise without a second round trip it would then have to trust
-- itself to have made. The join does the proving instead: the item must hang off
-- the QUESTION group that `response_group` (the row
-- LockCurrentAgentResponseForTerminal just locked, and which the caller reached
-- only by matching message uuid + conversation uuid + task_id +
-- meta.execution_generation) replies to. An id outside that one question matches
-- nothing and the statement reports 0 rows.
--
-- `reply_to_id` is the link, and it is written in the same statement that
-- creates both groups (InsertCurrentApplicationTurn / InsertCurrentAdhocTurn),
-- so it cannot be absent for a turn this path can reach.
--
-- NO item_type PREDICATE, deliberately. `AND item.item_type =
-- 'attachment_message'` reads like prudence and is dead code:
-- chat_messages_attachment's primary key IS the item's id (0127), so the join
-- to it already proves the item is an attachment and no payload row can exist
-- under a `text_message` item. It was written, then removed, because no test
-- could tell the two versions apart -- deleting the predicate left every case
-- green, including the one that names the question's own text item. An
-- unfalsifiable guard is worse than none: it invites the next reader to believe
-- the write is checked in a way it is not.
--
-- REPLACES `content` OUTRIGHT rather than appending a chunk. The value carried
-- across the seam is the complete array the column is to hold -- the scaffold's
-- header chunk, marker intact, plus the extracted text -- which is what makes a
-- redelivered terminal frame rewrite the same bytes instead of appending the
-- file's text a second time. An `||` append here would be idempotent only by
-- accident.
--
-- `content` is cast to json, NOT jsonb, for the reason 0127 records: the column
-- is `json` because the legacy runtime reads and writes the same table, and
-- jsonb's key reordering and whitespace normalisation would change the stored
-- bytes -- which for this value includes the `elitea_attachment` marker a later
-- turn's worker reads to decide the file has already been extracted.
UPDATE chat_messages_attachment AS attachment
SET content = sqlc.arg(content)::json
FROM chat_message_items AS item
JOIN chat_message_group AS question_group
  ON question_group.id = item.message_group_id
JOIN chat_message_group AS response_group
  ON response_group.reply_to_id = question_group.id
WHERE attachment.id = item.id
  AND item.id = sqlc.arg(item_id)::uuid
  AND response_group.id = sqlc.arg(response_message_group_id)::uuid;
