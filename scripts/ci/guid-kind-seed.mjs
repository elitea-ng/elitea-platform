// A row of every kind of object that the GUID switch converts (ADR-0068, Amendment 3,
// story #4687). The list of kinds is kindTable in kinds.go, read by guid-kinds.mjs;
// this file holds one seed entry for each, and a test fails when a kind has none.
//
// The same entries serve three jobs:
//   - the rehearsal and the PostgreSQL upgrade rehearsal seed the schema of this tree
//     ("strict": a row that cannot be written is an error, so a seed that went out of
//     date fails at once);
//   - the legs that start from a released version (kind and Compose, 7.11.0, 8.0.0,
//     8.1.0) seed the older schema ("tolerant": a column the release does not have is
//     left out, a table it does not have or a row it refuses is skipped and reported,
//     never an error).
//
// Every value is a SQL expression. A project kind gets one row in each of the first
// projects (the same old numbers in both); a kind that points at an object of
// a project points at the last row of that kind that the seed wrote, so the rows are
// linked (an eval run with its suite, dataset and results; a message with its trace
// steps and canvas; a bucket with its stored object).

import { fileURLToPath } from "node:url";

import { readKindTable, activeKinds } from "./guid-kinds.mjs";

const lit = (text) => `'${String(text).replaceAll("'", "''")}'`;
/** The id of the newest row of a table. */
const last = (table) => `(SELECT max(id) FROM ${table})`;
const digest = (word) => `decode(md5(${lit(word)}) || md5(${lit(`${word}-2`)}), 'hex')`;
const HEX64 = (letter) => lit(letter.repeat(64));

/**
 * Kinds that cannot be written in plain SQL, with the reason and the Go test that
 * covers them. Keep this list short: a kind here is not checked by the rehearsal.
 */
export const UNSEEDABLE = Object.freeze({});

/** Kinds whose rows the seed gets from elsewhere, and from where. */
export const SEEDED_ELSEWHERE = Object.freeze({
  project: "guid-switch-seed.mjs projectsSql makes the projects 2..N; project 1 is made by the shared migrations",
});

/**
 * One entry per kind: the seed rows, in the order of their references. `scope` says
 * where the rows live: "project" (a table of the schema p_<n>, once for each seeded
 * project), "project-shared" (a shared table with a project column, once for each
 * seeded project), "global" (a shared table, once). `rows(c)` gives the inserts of one
 * round: {table, values} with the table qualified, as {table, values, helper: true} for
 * a row of a table that is no kind but that a kind needs.
 *
 * `c.n` is the project number, `c.S` the schema of the project, `c.user` the users the
 * seed made (numbers), `c.first` is true in the first project.
 */
export const SEEDS = [
  // ── the first nine kinds
  { kind: "agent", scope: "project", rows: (c) => [{ table: `${c.S}.applications`, values: { name: lit("gsw agent"), owner_id: c.n } }] },
  { kind: "agent_version", scope: "project", rows: (c) => [{ table: `${c.S}.application_versions`, values: { application_id: last(`${c.S}.applications`), name: lit("gsw v1"), author_id: 1 } }] },
  { kind: "toolkit", scope: "project", rows: (c) => [{ table: `${c.S}.elitea_tools`, values: { name: lit("gsw toolkit"), type: lit("openapi"), owner_id: c.n, author_id: 1 } }] },
  { kind: "skill", scope: "project", rows: (c) => [{ table: `${c.S}.skills`, values: { name: lit("gsw skill"), description: lit("d"), owner_id: c.n, author_id: 1 } }] },
  { kind: "skill_version", scope: "project", rows: (c) => [{ table: `${c.S}.skill_versions`, values: { skill_id: last(`${c.S}.skills`), name: lit("gsw base"), instructions: lit("do it"), author_id: 1 } }] },
  { kind: "configuration", scope: "project", rows: (c) => [{ table: `${c.S}.configuration`, values: { project_id: c.n, elitea_title: lit("gsw configuration"), type: lit("openai"), section: lit("llm") } }] },
  {
    kind: "agent_team",
    scope: "project-shared",
    rows: (c) => [{ table: "elitea_chat.agent_teams", values: { project_id: c.n, name: lit("gsw team"), created_by: 1 } }],
  },

  // ── the identity kinds
  {
    kind: "user",
    scope: "global",
    rows: () => [2, 3].map((k) => ({ table: "public.auth_core__user", values: { email: lit(`gsw-user-${k}@example.test`), name: lit(`gsw user ${k}`) } })),
  },
  { kind: "role", scope: "global", rows: () => [{ table: "public.auth_core__role", values: { name: lit("gsw role"), mode: lit("default") } }] },
  { kind: "project_role", scope: "project-shared", rows: (c) => [{ table: "public.auth_core__project_role", values: { project_id: c.n, name: lit("gsw project role") } }] },
  { kind: "scope", scope: "global", rows: () => [{ table: "public.auth_core__scope", values: { name: lit("gsw.scope"), parent_id: "(SELECT min(id) FROM public.auth_core__scope)" } }] },
  { kind: "group", scope: "global", rows: () => [{ table: "centry.project_group", values: { name: lit("gsw group") } }] },
  {
    kind: "token",
    scope: "global",
    rows: () => [
      {
        table: "public.auth_core__token",
        values: { name: lit("gsw token"), user_id: 1, admin_access: lit("none"), admin_scopes: "'{}'::text[]", lookup_no: "(SELECT coalesce(max(lookup_no), 0) + 1 FROM public.auth_core__token)" },
      },
    ],
  },
  {
    kind: "scim_client",
    scope: "global",
    rows: () => [{ table: "elitea_auth.scim_clients", values: { name: lit("gsw scim"), auth_method: lit("bearer"), secret_hash: HEX64("a"), secret_hint: lit("abcd"), created_by: 1 } }],
  },
  {
    kind: "scim_group_binding",
    scope: "global",
    rows: () => [{ table: "elitea_auth.scim_group_bindings", values: { display_name: lit("gsw binding"), role_name: lit("admin"), mode: lit("administration") } }],
  },
  {
    kind: "attestation",
    scope: "project-shared",
    rows: (c) => [{ table: "elitea_lifecycle.attestations", values: { tenant_project_id: c.n, kind: lit("architecture"), subject_type: lit("agent"), subject_id: lit("1"), attester: lit("gsw"), recorded_by: 1 } }],
  },
  {
    kind: "identity_provider",
    scope: "global",
    rows: () => [{ table: "elitea_auth.identity_providers", values: { provider_key: lit("gsw-idp"), kind: lit("oidc"), display_name: lit("gsw idp"), config: "'{}'::jsonb" } }],
  },
  {
    kind: "native_authorization",
    scope: "global",
    rows: () => [
      {
        table: "elitea_auth.native_authorizations",
        values: {
          handle_hash: HEX64("a"),
          binder_hash: HEX64("b"),
          client_id: lit("gsw"),
          redirect_uri: lit("elitea://callback"),
          code_challenge: lit("a".repeat(43)),
          state: lit("s"),
          device_name: lit("gsw phone"),
          platform: lit("ios"),
          expires_at: "now() + interval '1 hour'",
        },
      },
    ],
  },
  {
    kind: "legal_hold",
    scope: "project-shared",
    rows: (c) => [{ table: "elitea_runtime.legal_holds", values: { scope: lit("project"), project_id: c.n, reason: lit("gsw case"), created_by: 1 } }],
  },
  {
    kind: "role_grant",
    scope: "global",
    rows: () => [{ table: "elitea_auth.admin_role_grants", values: { user_id: 1, role_name: lit("admin"), role_mode: lit("default"), action: lit("granted"), source: lit("bootstrap") } }],
  },

  // ── a chat
  {
    kind: "participant",
    scope: "project",
    rows: (c) => [
      { table: `${c.S}.chat_participants`, values: { entity_name: lit("application"), entity_meta: `jsonb_build_object('id', ${last(`${c.S}.applications`)}, 'project_id', ${c.n})`, kind: lit("agent") } },
    ],
  },
  { kind: "chat_folder", scope: "project", rows: (c) => [{ table: `${c.S}.chat_conversation_folders`, values: { name: lit("gsw folder"), owner_id: 1 } }] },
  {
    kind: "chat",
    scope: "project",
    rows: (c) => [{ table: `${c.S}.chat_conversations`, values: { name: lit("gsw chat"), author_id: 1, folder_id: last(`${c.S}.chat_conversation_folders`) } }],
  },
  {
    kind: "message_group",
    scope: "project",
    rows: (c) => [
      { table: `${c.S}.chat_message_group`, values: { conversation_id: last(`${c.S}.chat_conversations`), author_participant_id: last(`${c.S}.chat_participants`) } },
      { table: `${c.S}.chat_message_group`, values: { conversation_id: last(`${c.S}.chat_conversations`), reply_to_id: last(`${c.S}.chat_message_group`) } },
    ],
  },
  { kind: "message_item", scope: "project", rows: (c) => [{ table: `${c.S}.chat_message_items`, values: { item_type: lit("canvas"), order_index: 1, message_group_id: last(`${c.S}.chat_message_group`) } }] },
  { kind: "canvas_item", scope: "project", rows: (c) => [{ table: `${c.S}.chat_messages_canvas`, values: { id: last(`${c.S}.chat_message_items`), name: lit("gsw canvas"), canvas_type: lit("code") } }] },
  { kind: "canvas_version", scope: "project", rows: (c) => [{ table: `${c.S}.chat_canvas_versions`, values: { canvas_item_id: last(`${c.S}.chat_messages_canvas`), canvas_content: lit("print(1)") } }] },
  { kind: "trace_step", scope: "project", rows: (c) => [{ table: `${c.S}.chat_message_trace_step`, values: { message_group_id: last(`${c.S}.chat_message_group`), kind: lit("tool") } }] },
  {
    kind: "context_frame",
    scope: "project",
    rows: (c) => [
      {
        table: `${c.S}.chat_message_context_view_frames`,
        values: { conversation_id: last(`${c.S}.chat_conversations`), reader_participant_id: last(`${c.S}.chat_participants`), depth: 0, body: "'[]'::jsonb", entry_count: 0 },
      },
    ],
  },
  {
    kind: "message_feedback",
    scope: "project",
    rows: (c) => [
      {
        table: `${c.S}.chat_message_feedback`,
        values: { message_group_uuid: `(SELECT uuid FROM ${c.S}.chat_message_group WHERE id = ${last(`${c.S}.chat_message_group`)})`, user_id: 1, rating: 1 },
      },
    ],
  },
  {
    kind: "shared_chat_link",
    scope: "project-shared",
    rows: (c) => [
      { table: "elitea_chat.shared_chat_links", values: { token_hash: digest(`gsw-link-${c.n}`), project_id: c.n, conversation_id: last(`${c.S}.chat_conversations`), created_by: lit("1") } },
    ],
  },
  { kind: "chat_template", scope: "project-shared", rows: (c) => [{ table: "elitea_chat.chat_templates", values: { project_id: c.n, slot: 1, name: lit("gsw template"), created_by: 1 } }] },

  // ── tags, memory, folders, triggers, schedules, pins, rules
  { kind: "tag", scope: "project", rows: (c) => [{ table: `${c.S}.tags`, values: { name: lit("gsw tag") } }] },
  {
    kind: "agent_memory_entry",
    scope: "project",
    rows: (c) => [{ table: `${c.S}.agent_memory_entries`, values: { application_id: last(`${c.S}.applications`), kind: lit("fact"), content: lit("remembered"), written_by_kind: lit("agent") } }],
  },
  { kind: "personal_memory_entry", scope: "project", rows: (c) => [{ table: `${c.S}.personal_memory_entries`, values: { user_id: 1, content: lit("a person's note") } }] },
  { kind: "project_folder", scope: "project", rows: (c) => [{ table: `${c.S}.project_folders`, values: { entity_kind: lit("agent"), name: lit("gsw folder") } }] },
  {
    kind: "pipeline_trigger",
    scope: "project",
    rows: (c) => [
      {
        table: `${c.S}.pipeline_triggers`,
        values: {
          application_id: last(`${c.S}.applications`),
          version_id: last(`${c.S}.application_versions`),
          token_id: lit(`gsw-trigger-${c.n}`),
          token_hash: `decode(md5(${lit(`t-${c.n}`)}) || md5(${lit(`u-${c.n}`)}), 'hex')`,
          secret_name: lit("gsw_secret"),
          created_by: 1,
        },
      },
    ],
  },
  {
    kind: "pipeline_schedule",
    scope: "project",
    rows: (c) => [{ table: `${c.S}.pipeline_schedules`, values: { application_id: last(`${c.S}.applications`), version_id: last(`${c.S}.application_versions`), cron: lit("0 * * * *"), author_id: 1 } }],
  },
  {
    kind: "webhook_delivery",
    scope: "project",
    rows: (c) => [
      {
        helper: true,
        table: `${c.S}.inbound_webhooks`,
        values: {
          id: "gen_random_uuid()",
          name: lit("gsw hook"),
          application_id: last(`${c.S}.applications`),
          version_id: last(`${c.S}.application_versions`),
          target_kind: lit("pipeline"),
          owner_id: 1,
          secret_name: lit("gsw_hook_secret"),
          secret_hash: digest(`hook-${c.n}`),
          created_by: 1,
        },
      },
      {
        table: `${c.S}.inbound_webhook_deliveries`,
        values: { webhook_id: `(SELECT id FROM ${c.S}.inbound_webhooks ORDER BY created_at DESC LIMIT 1)`, outcome: lit("accepted"), http_status: 202, signature_result: lit("not_signed") },
      },
    ],
  },
  { kind: "conversation_skill", scope: "project", rows: (c) => [{ table: `${c.S}.conversation_skills`, values: { conversation_id: last(`${c.S}.chat_conversations`), skill_id: last(`${c.S}.skills`), pinned_by: 1 } }] },
  { kind: "skill_trust", scope: "project", rows: (c) => [{ table: `${c.S}.skill_trust`, values: { skill_id: last(`${c.S}.skills`), revision: HEX64("c") } }] },
  {
    kind: "skill_version_file",
    scope: "project",
    rows: (c) => [
      {
        table: `${c.S}.skill_version_files`,
        values: { skill_version_id: last(`${c.S}.skill_versions`), path: lit("README.md"), path_lower: lit("readme.md"), size_bytes: 1, sha256: HEX64("d"), content_type: lit("text/markdown") },
      },
    ],
  },
  { kind: "index_meta", scope: "project", rows: (c) => [{ table: `${c.S}.index_meta`, values: { toolkit_id: last(`${c.S}.elitea_tools`), name: lit("gsw index") } }] },
  { kind: "project_pin", scope: "project", rows: (c) => [{ table: `${c.S}.social_pins`, values: { entity_name: lit("application"), entity_id: last(`${c.S}.applications`), user_id: 1 } }] },
  { kind: "project_feedback", scope: "project", rows: (c) => [{ table: `${c.S}.social_feedbacks`, values: { entity_name: lit("application"), entity_id: last(`${c.S}.applications`), user_id: 1, rating: 5 } }] },
  { kind: "social_like", scope: "project", rows: (c) => [{ table: `${c.S}.social_likes`, values: { entity_name: lit("application"), entity_id: last(`${c.S}.applications`), user_id: 1 } }] },
  {
    kind: "social_pin",
    scope: "project-shared",
    rows: (c) => [{ table: "centry.social_pins", values: { entity: lit("application"), user_id: 1, project_id: c.n, entity_id: last(`${c.S}.applications`) } }],
  },
  { kind: "social_feedback", scope: "project-shared", rows: (c) => [{ table: "centry.social_feedbacks", values: { user_id: 1, description: lit("gsw"), rating: 5, project_id: c.n } }] },
  {
    kind: "http_action_rule",
    scope: "project-shared",
    rows: (c) => [
      {
        table: "elitea_runtime.http_action_rules",
        values: {
          project_id: c.n,
          name: lit(`gsw.rule${c.n}`),
          origin: lit("https://example.test"),
          path_template: lit("/x"),
          method: lit("GET"),
          configuration_id: last(`${c.S}.configuration`),
          toolkit: lit("gsw"),
          tool: lit("gsw"),
          created_by: 1,
          updated_by: 1,
        },
      },
    ],
  },
  {
    kind: "db_action_rule",
    scope: "project-shared",
    rows: (c) => [
      {
        table: "elitea_runtime.db_action_rules",
        values: { project_id: c.n, name: lit(`gsw.db${c.n}`), configuration_id: last(`${c.S}.configuration`), dialect: lit("postgres"), database_name: lit("gsw"), mode: lit("read"), created_by: 1, updated_by: 1 },
      },
    ],
  },
  {
    kind: "run_cap_override",
    scope: "project-shared",
    rows: (c) => [
      {
        table: "elitea_runtime.run_cap_overrides",
        values: { project_id: c.n, conversation_uuid: lit("gsw-conversation"), source_message_id: lit("gsw-message"), cap: lit("max_spend"), granted_by: 1, expires_at: "now() + interval '1 hour'" },
      },
    ],
  },

  // ── evaluations and monitoring
  { kind: "eval_dataset", scope: "project", rows: (c) => [{ table: `${c.S}.eval_datasets`, values: { name: lit("gsw dataset"), application_id: last(`${c.S}.applications`) } }] },
  { kind: "eval_dataset_case", scope: "project", rows: (c) => [{ table: `${c.S}.eval_dataset_cases`, values: { dataset_id: last(`${c.S}.eval_datasets`), input: lit("a question") } }] },
  {
    kind: "eval_dimension",
    scope: "project",
    rows: (c) => [
      {
        table: `${c.S}.eval_dimensions`,
        values: { name: lit("gsw dimension"), allowed_engines: "ARRAY['ai']::text[]", scale_type: lit("continuous"), scale_min: 0, scale_max: 100, polarity: lit("higher_better"), application_id: last(`${c.S}.applications`) },
      },
    ],
  },
  { kind: "eval_suite", scope: "project", rows: (c) => [{ table: `${c.S}.eval_suites`, values: { name: lit("gsw suite") } }] },
  {
    kind: "eval_run",
    scope: "project",
    rows: (c) => [
      { table: `${c.S}.eval_runs`, values: { dataset_id: last(`${c.S}.eval_datasets`), application_id: last(`${c.S}.applications`), application_version_id: last(`${c.S}.application_versions`) } },
    ],
  },
  {
    kind: "eval_case_run",
    scope: "project",
    rows: (c) => [{ table: `${c.S}.eval_case_runs`, values: { run_id: last(`${c.S}.eval_runs`), dataset_case_id: last(`${c.S}.eval_dataset_cases`), execution_id: lit("gsw-exec") } }],
  },
  {
    kind: "eval_result",
    scope: "project",
    rows: (c) => [
      {
        table: `${c.S}.eval_results`,
        values: { run_id: last(`${c.S}.eval_runs`), dataset_case_id: last(`${c.S}.eval_dataset_cases`), dimension_id: last(`${c.S}.eval_dimensions`), status: lit("ok"), native_score: 1, normalized_score: 50 },
      },
    ],
  },
  {
    kind: "eval_human_score",
    scope: "project",
    rows: (c) => [
      {
        table: `${c.S}.eval_human_scores`,
        values: { run_id: last(`${c.S}.eval_runs`), dataset_case_id: last(`${c.S}.eval_dataset_cases`), dimension_id: last(`${c.S}.eval_dimensions`), native_score: 1, normalized_score: 50, reviewer_id: 1 },
      },
    ],
  },
  {
    kind: "monitoring_run",
    scope: "project",
    rows: (c) => [{ table: `${c.S}.monitoring_runs`, values: { application_id: last(`${c.S}.applications`), application_version_id: last(`${c.S}.application_versions`), mode: lit("live") } }],
  },
  {
    kind: "monitoring_turn",
    scope: "project",
    rows: (c) => [
      {
        table: `${c.S}.monitoring_turn_results`,
        values: {
          run_id: last(`${c.S}.monitoring_runs`),
          conversation_id: last(`${c.S}.chat_conversations`),
          conversation_uuid: `(SELECT uuid FROM ${c.S}.chat_conversations WHERE id = ${last(`${c.S}.chat_conversations`)})`,
          question_group_uuid: "gen_random_uuid()",
          response_group_uuid: "gen_random_uuid()",
          text_digest: "sha256('x')",
          answering_version_id: last(`${c.S}.application_versions`),
          label: lit("Turn 1"),
          status: lit("ok"),
          score: 50,
        },
      },
    ],
  },

  // ── releases, governance, the Marketplace
  {
    kind: "release",
    scope: "project-shared",
    rows: (c) => [
      {
        table: "elitea_lifecycle.application_releases",
        values: {
          tenant_project_id: c.n,
          application_id: last(`${c.S}.applications`),
          application_version_id: last(`${c.S}.application_versions`),
          name: lit("gsw release"),
          definition_digest: "decode(repeat('0a', 32), 'hex')",
          definition: "'{}'::jsonb",
        },
      },
    ],
  },
  {
    kind: "version_revision",
    scope: "project-shared",
    rows: (c) => [
      {
        table: "elitea_lifecycle.version_revisions",
        values: { tenant_project_id: c.n, application_id: last(`${c.S}.applications`), application_version_id: last(`${c.S}.application_versions`), revision: 1, snapshot: "'{}'::jsonb" },
      },
    ],
  },
  {
    kind: "release_gate",
    scope: "project-shared",
    rows: (c) => [
      {
        table: "elitea_lifecycle.release_gates",
        values: { tenant_project_id: c.n, application_id: last(`${c.S}.applications`), kind: lit("change"), candidate_version_id: last(`${c.S}.application_versions`), current_release_id: "(SELECT max(id) FROM elitea_lifecycle.application_releases WHERE tenant_project_id = " + c.n + ")" },
      },
    ],
  },
  {
    kind: "change_request",
    scope: "project-shared",
    rows: (c) => [
      {
        table: "elitea_lifecycle.change_requests",
        values: {
          tenant_project_id: c.n,
          application_id: last(`${c.S}.applications`),
          kind: lit("release"),
          risk_tier: lit("low"),
          proposed_by: 1,
          summary: lit("publish it"),
          version_name: lit("gsw"),
          candidate_version_id: last(`${c.S}.application_versions`),
          release_id: "(SELECT max(id) FROM elitea_lifecycle.application_releases WHERE tenant_project_id = " + c.n + ")",
          gate_id: last("elitea_lifecycle.release_gates"),
        },
      },
    ],
  },
  {
    kind: "change_request_approval",
    scope: "project-shared",
    rows: () => [{ table: "elitea_lifecycle.change_request_approvals", values: { change_request_id: last("elitea_lifecycle.change_requests"), proposed_by: 1, approver_id: "(SELECT max(id) FROM public.auth_core__user)" } }],
  },
  {
    kind: "agent_proposal",
    scope: "project-shared",
    rows: (c) => [
      {
        table: "elitea_lifecycle.agent_proposals",
        values: {
          project_id: c.n,
          proposer_application_id: last(`${c.S}.applications`),
          proposed_for_user_id: 1,
          execution_id: lit("gsw-exec"),
          ephemeral_agent_id: lit("a_00000001"),
          spec_digest: HEX64("a"),
          rationale: lit("r"),
          draft: "'{}'::jsonb",
        },
      },
    ],
  },
  {
    kind: "workforce_proposal",
    scope: "project-shared",
    rows: (c) => [
      {
        table: "elitea_lifecycle.agent_workforce_proposals",
        values: { project_id: c.n, application_id: last(`${c.S}.applications`), kind: lit("demote"), stage: lit("demote"), source: lit("person"), proposed_by_user_id: 1, rationale: lit("r"), evidence_digest: HEX64("b") },
      },
    ],
  },
  {
    kind: "automatic_action",
    scope: "project-shared",
    rows: (c) => [
      {
        table: "elitea_lifecycle.agent_automatic_actions",
        values: {
          project_id: c.n,
          application_id: last(`${c.S}.applications`),
          kind: lit("auto_hire"),
          rule: lit("r_hire"),
          proposal_id: last("elitea_lifecycle.agent_workforce_proposals"),
          status: lit("applied"),
          evidence: "'{}'::jsonb",
          evidence_digest: HEX64("c"),
        },
      },
    ],
  },
  { kind: "monitoring_consent", scope: "project-shared", rows: (c) => [{ table: "elitea_lifecycle.monitoring_consents", values: { tenant_project_id: c.n, state: lit("granted"), decided_by: 1 } }] },
  {
    // The rehearsal has listings already (guid-switch-seed.mjs); a leg that starts from a release adds its own.
    kind: "listing",
    scope: "marketplace",
    rows: (c) => [
      { table: "elitea_marketplace.listings", values: { kind: lit("team"), source_project_id: c.n, source_entity_id: last("elitea_chat.agent_teams"), entity_id: "NULL::bigint", name: lit(`gsw listing ${c.n}`) } },
      {
        helper: true,
        table: "elitea_marketplace.listing_versions",
        values: { listing_id: last("elitea_marketplace.listings"), version_id: 1, name: lit("v1"), digest: digest(`gsw-listing-${c.n}`), definition: "'{}'::jsonb" },
      },
    ],
  },
  {
    kind: "listing_feedback",
    scope: "marketplace",
    rows: () => [
      {
        table: "elitea_marketplace.listing_feedback",
        values: {
          listing_id: "(SELECT min(listing_id) FROM elitea_marketplace.listing_versions)",
          version_id: "(SELECT min(version_id) FROM elitea_marketplace.listing_versions WHERE listing_id = (SELECT min(listing_id) FROM elitea_marketplace.listing_versions))",
          kind: lit("review"),
          rating: 5,
          author_kind: lit("person"),
          author_user_id: "(SELECT max(id) FROM public.auth_core__user)",
          project_id: 1,
        },
      },
    ],
  },
  {
    kind: "agent_heartbeat",
    scope: "project-shared",
    rows: (c) => [
      {
        table: "elitea_runtime.agent_heartbeats",
        values: { wake_id: "gen_random_uuid()", project_id: c.n, application_id: last(`${c.S}.applications`), release_id: "NULL::bigint", owner_user_id: 1, outcome: lit("no_op") },
      },
    ],
  },
  {
    kind: "delegation_grant",
    scope: "project",
    rows: (c) => [
      // The grant is between two agents of the project, and the callee has a version: a grant whose end is gone is dropped by the switch.
      { helper: true, table: `${c.S}.applications`, values: { name: lit("gsw callee"), owner_id: c.n } },
      { helper: true, table: `${c.S}.application_versions`, values: { application_id: last(`${c.S}.applications`), name: lit("gsw callee v1"), author_id: 1 } },
      {
        table: `${c.S}.delegation_grants`,
        values: {
          project_id: c.n,
          caller_entity_id: `(SELECT max(id) FROM ${c.S}.applications WHERE id < ${last(`${c.S}.applications`)})`,
          callee_entity_id: last(`${c.S}.applications`),
          edge_kind: lit("sub_agent"),
          callee_version_id: last(`${c.S}.application_versions`),
          requested_set: "'[]'::jsonb",
          requested_digest: HEX64("a"),
          grant_set: "'[]'::jsonb",
          digest: HEX64("a"),
          state: lit("pending"),
        },
      },
    ],
  },

  // ── storage, MCP servers, notifications, signals
  {
    kind: "connector_request",
    scope: "project-shared",
    rows: (c) => [
      { table: "centry.connector_requests", values: { project_id: c.n, target_kind: lit("custom_mcp"), target: lit("https://example.test/mcp"), toolkit_type: lit("mcp"), project_ids: `ARRAY[${c.n}]::bigint[]`, origin: lit("user"), requested_by: 1 } },
    ],
  },
  {
    kind: "moderation_state",
    scope: "project-shared",
    rows: (c) => [{ table: "centry.moderation_state", values: { user_id: 1, project_id: c.n, issue_type: lit("report"), description: lit("gsw") } }],
  },
  {
    kind: "notification",
    scope: "project-shared",
    rows: (c) => [
      {
        table: "centry.notifications",
        values: { uuid: "gen_random_uuid()", is_seen: "false", project_id: c.n, user_id: 1, meta: "jsonb_build_object('bucket_id', (SELECT max(id) FROM elitea_storage.buckets))", event_type: lit("gsw_test"), created_at: "now()", updated_at: "now()" },
      },
    ],
  },
  { kind: "project_quota", scope: "project-shared", rows: (c) => [{ table: "centry.project_quota", values: { project_id: c.n } }] },
  { kind: "schedule", scope: "project-shared", rows: (c) => [{ table: "centry.schedule", values: { name: lit(`gsw schedule ${c.n}`), project_id: c.n, cron: lit("0 * * * *"), rpc_func: lit("gsw") } }] },
  { kind: "statistic", scope: "project-shared", rows: (c) => [{ table: "centry.statistic", values: { project_id: c.n } }] },
  {
    kind: "mcp_prebuilt_server",
    scope: "global",
    rows: () => [{ table: "elitea_mcp.prebuilt_servers", values: { catalogue_key: lit("gsw-catalogue"), display_name: lit("gsw prebuilt"), server_url: lit("https://example.test/mcp") } }],
  },
  { kind: "mcp_server", scope: "project-shared", rows: (c) => [{ table: "elitea_mcp.registered_servers", values: { project_id: c.n, name: lit(`gsw server ${c.n}`) } }] },
  { kind: "mcp_tool", scope: "project-shared", rows: () => [{ table: "elitea_mcp.registered_tools", values: { server_id: last("elitea_mcp.registered_servers"), name: lit("gsw_tool"), ordinal: 0 } }] },
  {
    kind: "suspension",
    scope: "project-shared",
    rows: (c) => [{ table: "elitea_runtime.execution_suspensions", values: { scope: lit("project"), project_id: c.n, scope_key: lit(String(c.n)), reason: lit("gsw"), actor_id: 1 } }],
  },
  {
    kind: "retention_policy",
    scope: "project-shared",
    rows: (c) => [
      {
        table: "elitea_runtime.retention_policy",
        values: { data_class: lit("conversation"), scope: lit("project"), project_id: c.n, min_age_days: 0, max_age_days: 30, allow_project_override: "false" },
      },
    ],
  },
  {
    kind: "security_signal_route",
    scope: "global",
    rows: () => [
      {
        table: "elitea_runtime.security_signal_notification_routes",
        values: { name: lit("gsw route"), min_severity: lit("high"), min_confidence: lit("medium"), recipient_kind: lit("users"), recipient_user_ids: "'{1,2}'::bigint[]", channels: "'{bell}'::text[]" },
      },
    ],
  },
  {
    kind: "security_signal_digest",
    scope: "global",
    rows: () => [
      {
        table: "elitea_runtime.security_signal_notification_digests",
        values: { route_id: last("elitea_runtime.security_signal_notification_routes"), recipient_user_id: 1, digest_at: "date_trunc('hour', now())", state: lit("pending"), payload: "'{}'::jsonb" },
      },
    ],
  },
  {
    kind: "security_signal_response",
    scope: "global",
    rows: () => [
      {
        table: "elitea_runtime.security_signal_responses",
        values: {
          kind: lit("throttle_user"),
          target_user_id: 1,
          cause: lit("manual"),
          cause_event_id: "gen_random_uuid()",
          cause_project_id: 1,
          requests_per_min: 10,
          started_at: "now()",
          expires_at: "now() + interval '1 hour'",
        },
      },
    ],
  },
  {
    kind: "security_signal_review",
    scope: "global",
    rows: () => [
      { table: "elitea_runtime.security_signal_reviews", values: { signal_id: 1, project_id: 1, state: lit("acknowledged"), reviewer_user_id: 1, response_id: last("elitea_runtime.security_signal_responses") } },
    ],
  },
  {
    kind: "security_signal_window",
    scope: "global",
    rows: () => [
      {
        table: "elitea_runtime.security_signal_windows",
        values: {
          window_key: lit("gsw-window"),
          window_start: "now() - interval '1 hour'",
          window_end: "now()",
          partition: lit("1"),
          project_id: 1,
          signal_type: lit("gsw.type"),
          first_event_id: "gen_random_uuid()",
          first_seen: "now() - interval '1 hour'",
          last_seen: "now()",
        },
      },
    ],
  },
  {
    kind: "bucket",
    scope: "project-shared",
    rows: (c) => [{ table: "elitea_storage.buckets", values: { project_id: c.n, name: lit(`gsw-bucket-${c.n}`) } }],
  },
  {
    kind: "stored_object",
    scope: "project-shared",
    rows: () => [{ table: "elitea_storage.objects", values: { bucket_id: last("elitea_storage.buckets"), key: lit("gsw/object.txt"), byte_length: 3 } }],
  },
];

/** The kinds of the table in kinds.go that have no entry here, and the entries of a kind the table no longer has. */
export function seedGaps(kinds = activeKinds(readKindTable())) {
  const wanted = new Set(kinds.map((k) => k.name));
  const have = new Set(SEEDS.map((s) => s.kind));
  const known = new Set([...Object.keys(UNSEEDABLE), ...Object.keys(SEEDED_ELSEWHERE)]);
  return {
    missing: [...wanted].filter((k) => !have.has(k) && !known.has(k)),
    surplus: [...have].filter((k) => !wanted.has(k)),
    unseedableButSeeded: [...known].filter((k) => have.has(k)),
  };
}

const SETUP = `CREATE TEMP TABLE gsw_report (kind text, outcome text);
CREATE FUNCTION pg_temp.gsw_put(kind text, tbl text, vals jsonb, strict boolean, helper boolean) RETURNS void LANGUAGE plpgsql AS $f$
DECLARE cols text; exprs text; rel regclass := to_regclass(tbl);
BEGIN
  IF rel IS NULL THEN
    IF strict THEN RAISE EXCEPTION 'the table % does not exist', tbl; END IF;
    IF NOT helper THEN INSERT INTO pg_temp.gsw_report VALUES (kind, 'no table ' || tbl); END IF;
    RETURN;
  END IF;
  SELECT string_agg(quote_ident(e.key), ', '), string_agg(e.value, ', ') INTO cols, exprs
    FROM jsonb_each_text(vals) AS e
   WHERE strict OR EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = rel AND a.attname = e.key AND NOT a.attisdropped AND a.attnum > 0);
  BEGIN
    EXECUTE format('INSERT INTO %s (%s) SELECT %s', tbl, cols, exprs);
    IF NOT helper THEN INSERT INTO pg_temp.gsw_report VALUES (kind, 'ok'); END IF;
  EXCEPTION WHEN others THEN
    IF strict THEN RAISE; END IF;
    IF NOT helper THEN INSERT INTO pg_temp.gsw_report VALUES (kind, 'failed: ' || left(replace(SQLERRM, E'\\n', ' '), 200)); END IF;
  END;
END $f$;
`;

function put(entry, row, strict) {
  const values = JSON.stringify(Object.fromEntries(Object.entries(row.values).map(([k, v]) => [k, String(v)]))).replaceAll("'", "''");
  return `SELECT pg_temp.gsw_put('${entry.kind}', '${row.table}', '${values}'::jsonb, ${strict}, ${row.helper ? "true" : "false"});`;
}

/**
 * The SQL that seeds a database. `projects` are the project numbers of the schemas
 * that exist (the first ones are seeded); `strict` is for the schema of this tree.
 * With `report`, the SQL ends with one line "<kind>|<outcome>" for each row written
 * or refused, so a leg that starts from a release can say what it skipped.
 */
export function kindSeedSql({ projects, strict, report = false, marketplace = !strict, seeded = 2, transaction = true } = {}) {
  if (!Array.isArray(projects) || projects.length === 0) throw new Error("kindSeedSql needs the numbers of the projects");
  const chosen = projects.slice(0, seeded);
  const out = [transaction ? "BEGIN;" : "", SETUP];
  // Entries that belong to a project are written project by project, so that a row
  // that points at "the last" row of a shared table finds the one of its own project.
  let run = [];
  const flush = () => {
    for (const n of chosen) for (const entry of run) for (const row of entry.rows({ n, S: `p_${n}` })) out.push(put(entry, row, strict));
    run = [];
  };
  for (const entry of SEEDS) {
    if (entry.scope === "marketplace" && !marketplace) continue;
    if (entry.scope === "global" || entry.scope === "marketplace") {
      flush();
      for (const row of entry.rows({ n: chosen[0], S: `p_${chosen[0]}` })) out.push(put(entry, row, strict));
    } else {
      run.push(entry);
    }
  }
  flush();
  if (report) out.push("SELECT kind || '|' || outcome FROM pg_temp.gsw_report;");
  if (transaction) out.push("COMMIT;");
  return out.join("\n") + "\n";
}

/** Reads the report lines of kindSeedSql into {seeded: [kinds], skipped: {kind: reason}}. */
export function parseSeedReport(text) {
  const seeded = new Set();
  const skipped = {};
  for (const line of text.split("\n")) {
    const at = line.indexOf("|");
    if (at < 0) continue;
    const kind = line.slice(0, at);
    const outcome = line.slice(at + 1).trim();
    if (outcome === "ok") seeded.add(kind);
    else skipped[kind] ??= outcome;
  }
  for (const kind of seeded) delete skipped[kind];
  return { seeded: [...seeded].sort(), skipped };
}

/** The numbers of the project schemas of a database, as a SQL query that prints one number a line. */
export const PROJECT_NUMBERS_SQL = `SELECT (regexp_match(nspname, '^p_([0-9]+)$'))[1] FROM pg_namespace WHERE nspname ~ '^p_[0-9]+$' ORDER BY 1::int`;

if (process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]) {
  const projects = (process.argv[2] ?? "1,2").split(",").map(Number);
  process.stdout.write(kindSeedSql({ projects, strict: process.argv[3] !== "tolerant", report: true }));
}
