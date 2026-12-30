#!/usr/bin/env node
// Test data for the GUID switch rehearsal (ADR-0068, story 27).
//
// It writes SQL that fills a database of the preparation release (every id is
// still a number) with data of every kind that the switch converts: several
// projects that have the same object numbers, agents and their versions,
// toolkits, skills, chats with participants, pins and messages, folders,
// pipeline triggers and schedules, webhooks, agent teams, Marketplace listings
// and installs, runs that are open, paused and ended, legal holds, audit rows,
// the budget ledger, notifications, vault rows and the evidence of credentials.
//
// The size is a parameter, so the same file serves a job of a few seconds and a
// rehearsal on a large copy. Nothing here is random: two runs write the same
// rows, so the checks compare numbers, not guesses.
//
// Every kind in kindTable (kinds.go) gets at least one row: guid-kind-seed.mjs holds
// the entry of each, with references between them (an eval run with its suite and
// results, a release with its gate, a bucket with its stored object, a signal route
// with its digest), and the rehearsal reads the kind table itself, so a kind that is
// added there and not seeded fails the job.
//
// What it does not write, and why: sealed secrets (they need the key ring of the
// deployment), identity bindings and releases with a valid digest (the digest is
// computed by the server code), and the sessions of the agent worker, which live
// in a second database (agentStateSql writes numbered rows there; the check only
// proves that the switch deletes them). The Go tests of internal/guidswitch
// cover those.
//
// Usage: node scripts/ci/guid-switch-seed.mjs [--projects N] [--agents N] ...  > seed.sql
// Project 1 is the public project (it exists after the shared migrations).

import { fileURLToPath } from "node:url";

import { kindSeedSql } from "./guid-kind-seed.mjs";

export const DEFAULT_SIZE = Object.freeze({
  projects: 30, // including project 1
  agents: 6, // per project, each with 2 versions
  toolkits: 4, // per project
  skills: 2, // per project
  chats: 8, // per project
  messages: 5, // per chat
  listings: 10, // agent listings from other projects; each also has a skill and a team listing
});

/** The rows of one project's seed that the checks count. */
export function expectedCounts(size) {
  const s = normalize(size);
  return {
    projects: s.projects,
    applications: s.projects * s.agents + s.listings, // the twins of the listings live in project 1
    chats: s.projects * s.chats,
    messageGroups: s.projects * s.chats * s.messages,
    toolkits: s.projects * s.toolkits,
    skills: s.projects * s.skills + 1, // one twin of the skill listing
    triggers: s.projects * s.agents,
    webhooks: s.projects,
    agentTeams: s.projects,
    listings: s.listings + 2,
    holds: Math.min(s.projects, 4) + Math.min(s.projects, 4),
    runs: s.projects * 3,
  };
}

export function normalize(size = {}) {
  const out = { ...DEFAULT_SIZE };
  for (const key of Object.keys(DEFAULT_SIZE)) {
    if (size[key] === undefined) continue;
    const value = Number(size[key]);
    if (!Number.isInteger(value) || value < 1) throw new Error(`--${key} must be a whole number of at least 1`);
    out[key] = value;
  }
  if (out.projects < 2) throw new Error("--projects must be at least 2: the same object number in two projects is the case that matters");
  if (out.listings > out.agents * (out.projects - 1)) {
    out.listings = out.agents * (out.projects - 1);
  }
  return out;
}

const ZERO32 = "decode(repeat('00', 32), 'hex')";

/** SQL of one project's own tables (schema p_<n>). */
function projectSql(n, s) {
  const p = `p_${n}`;
  const A = s.agents;
  const out = [];
  out.push(`-- project ${n}`);
  out.push(`INSERT INTO ${p}.applications (name, owner_id) SELECT 'agent ' || g, 1 FROM generate_series(1, ${A}) g;`);
  out.push(
    `INSERT INTO ${p}.application_versions (application_id, name, author_id) SELECT a, 'v' || v, 1 FROM generate_series(1, ${A}) a, generate_series(1, 2) v ORDER BY a, v;`,
  );
  out.push(
    `INSERT INTO ${p}.elitea_tools (name, type, owner_id, author_id) SELECT 'toolkit ' || g, CASE WHEN g % 3 = 0 THEN 'mcp' ELSE 'openapi' END, 1, 1 FROM generate_series(1, ${s.toolkits}) g;`,
  );
  out.push(
    `INSERT INTO ${p}.entity_tool_mapping (entity_version_id, entity_type, tool_id, entity_id) SELECT (a - 1) * 2 + 2, 'agent', ((a - 1) % ${s.toolkits}) + 1, a FROM generate_series(1, ${A}) a;`,
  );
  out.push(
    `INSERT INTO ${p}.skills (name, description, owner_id, author_id) SELECT 'skill ' || g, 'd', 1, 1 FROM generate_series(1, ${s.skills}) g;`,
  );
  out.push(
    `INSERT INTO ${p}.skill_versions (skill_id, name, instructions, author_id) SELECT g, 'base', 'do the thing', 1 FROM generate_series(1, ${s.skills}) g;`,
  );
  out.push(
    `INSERT INTO ${p}.entity_skill_mapping (entity_version_id, entity_type, skill_id) SELECT (a - 1) * 2 + 2, 'agent', ((a - 1) % ${s.skills}) + 1 FROM generate_series(1, ${A}) a;`,
  );
  // Folders, chats (one in four sits in a folder), their participants.
  out.push(`INSERT INTO ${p}.chat_conversation_folders (name, owner_id) VALUES ('work', 1), ('later', 1);`);
  out.push(
    `INSERT INTO ${p}.chat_conversations (name, author_id, folder_id, meta) SELECT 'chat ' || g, 1, CASE WHEN g % 4 = 0 THEN 1 END, '{}'::jsonb FROM generate_series(1, ${s.chats}) g;`,
  );
  out.push(
    `INSERT INTO ${p}.chat_participants (entity_name, entity_meta, kind) SELECT 'application', jsonb_build_object('id', ((g - 1) % ${A}) + 1, 'project_id', ${n}), 'agent' FROM generate_series(1, ${s.chats}) g;`,
  );
  out.push(
    `INSERT INTO ${p}.chat_participants (entity_name, entity_meta, kind) SELECT 'user', jsonb_build_object('id', 1), 'human' FROM generate_series(1, ${s.chats}) g;`,
  );
  out.push(
    `INSERT INTO ${p}.chat_participant_mapping (conversation_id, participant_id) SELECT g, g FROM generate_series(1, ${s.chats}) g UNION ALL SELECT g, g + ${s.chats} FROM generate_series(1, ${s.chats}) g;`,
  );
  out.push(
    `INSERT INTO ${p}.chat_message_group (conversation_id) SELECT c FROM generate_series(1, ${s.chats}) c, generate_series(1, ${s.messages}) m ORDER BY c;`,
  );
  out.push(
    `INSERT INTO ${p}.chat_message_items (item_type, order_index, message_group_id) SELECT 'text', 1, id FROM ${p}.chat_message_group ORDER BY id;`,
  );
  out.push(`INSERT INTO ${p}.chat_messages_text (id, content) SELECT id, 'message ' || id FROM ${p}.chat_message_items ORDER BY id;`);
  // Pins, folders of the project, memory.
  out.push(
    `INSERT INTO ${p}.social_pins (entity_name, entity_id, user_id) SELECT 'application', a, 1 FROM generate_series(1, LEAST(${A}, 2)) a;`,
  );
  out.push(`INSERT INTO ${p}.social_likes (entity_name, entity_id, user_id) VALUES ('application', 1, 1);`);
  out.push(`INSERT INTO ${p}.project_entity_pins (user_id, entity_kind, entity_id) VALUES (1, 'agent', 1), (1, 'skill', 1);`);
  out.push(`INSERT INTO ${p}.project_folders (entity_kind, name) VALUES ('agent', 'shared');`);
  out.push(`INSERT INTO ${p}.project_folder_items (entity_kind, entity_id, folder_id) SELECT 'agent', a, 1 FROM generate_series(1, LEAST(${A}, 3)) a;`);
  out.push(
    `INSERT INTO ${p}.agent_memory_entries (application_id, kind, content, written_by_kind) SELECT a, 'fact', 'remembered ' || a, 'agent' FROM generate_series(1, LEAST(${A}, 3)) a;`,
  );
  // Pipeline triggers (one per agent, on the latest version), their deliveries, schedules.
  out.push(
    `INSERT INTO ${p}.pipeline_triggers (application_id, version_id, token_id, token_hash, secret_name, created_by) SELECT a, (a - 1) * 2 + 2, 'trg-${n}-' || a, decode(md5('${n}-' || a) || md5(a || '-${n}'), 'hex'), 'secret_' || a, 1 FROM generate_series(1, ${A}) a;`,
  );
  out.push(
    `INSERT INTO ${p}.pipeline_trigger_deliveries (token_id, delivery_key) SELECT 'trg-${n}-' || a, repeat('d', 32) FROM generate_series(1, ${A}) a;`,
  );
  out.push(
    `INSERT INTO ${p}.pipeline_schedules (application_id, version_id, cron, author_id) SELECT a, (a - 1) * 2 + 2, '0 * * * *', 1 FROM generate_series(1, LEAST(${A}, 2)) a;`,
  );
  return out.join("\n");
}

/** SQL of the tables that all projects share. */
function sharedSql(s) {
  const P = s.projects;
  const out = [];
  out.push("-- shared tables");
  out.push(
    `INSERT INTO elitea_chat.agent_teams (project_id, name, created_by) SELECT p, 'team', 1 FROM generate_series(1, ${P}) p;`,
  );
  out.push(
    `INSERT INTO elitea_chat.agent_team_members (team_id, position, application_id, agent_project_id, version_id) SELECT p, 1, 1, p, 2 FROM generate_series(1, ${P}) p;`,
  );
  out.push(
    `INSERT INTO public.webhooks (project_id, url, events) SELECT p::text, 'https://hooks.example.test/' || p, ARRAY['run.finished'] FROM generate_series(1, ${P}) p;`,
  );
  out.push(
    `INSERT INTO public.webhook_deliveries (webhook_id, project_id, event, status, attempts, payload) SELECT id, project_id, 'run.finished', 'success', 1, '{}'::jsonb FROM public.webhooks;`,
  );
  // Marketplace: the twins of agent listings are agents of project 1 (the public
  // project), two versions each. The listings come from the projects 2..P.
  const L = s.listings;
  const A = s.agents;
  out.push(
    `INSERT INTO p_1.applications (name, owner_id) SELECT 'listing twin ' || g, 1 FROM generate_series(1, ${L}) g;`,
  );
  out.push(
    `INSERT INTO p_1.application_versions (application_id, name, author_id) SELECT ${A} + g, 'v' || v, 1 FROM generate_series(1, ${L}) g, generate_series(1, 2) v ORDER BY g, v;`,
  );
  out.push(`INSERT INTO p_1.skills (name, description, owner_id, author_id) VALUES ('listing twin skill', 'd', 1, 1);`);
  out.push(
    `INSERT INTO p_1.skill_versions (skill_id, name, instructions, author_id) SELECT max(id), 'base', 'i', 1 FROM p_1.skills;`,
  );
  // Listing g comes from project 2 + (g-1) % (P-1), agent 1 + (g-1) / (P-1).
  out.push(
    `INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, entity_id, name)
SELECT 'agent', 2 + (g - 1) % ${P - 1}, 1 + (g - 1) / ${P - 1}, ${A} + g, 'agent listing ' || g FROM generate_series(1, ${L}) g ORDER BY g;`,
  );
  out.push(
    `INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, entity_id, name) VALUES
  ('skill', 2, 1, (SELECT max(id) FROM p_1.skills), 'skill listing'),
  ('team', 2, (SELECT min(id) FROM elitea_chat.agent_teams WHERE project_id = 2), NULL, 'team listing');`,
  );
  // A publish stores on the twin where it comes from.
  for (const [kind, table] of [
    ["agent", "applications"],
    ["skill", "skills"],
  ]) {
    out.push(
      `UPDATE p_1.${table} AS e SET shared_owner_id = l.source_project_id, shared_id = l.source_entity_id FROM elitea_marketplace.listings AS l WHERE l.kind = '${kind}' AND l.entity_id = e.id;`,
    );
  }
  out.push(
    `INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition)
SELECT g, ${2 * A} + (g - 1) * 2 + v, 'v' || v, decode(md5(g || '-' || v) || md5(v || '-' || g), 'hex'), '{}'::jsonb FROM generate_series(1, ${L}) g, generate_series(1, 2) v;`,
  );
  out.push(
    `INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition) VALUES
  (${L + 1}, (SELECT max(id) FROM p_1.skill_versions), 'v1', decode(repeat('02', 32), 'hex'), '{}'),
  (${L + 2}, 1, 'team v1', decode(repeat('03', 32), 'hex'), '{}'),
  (${L + 2}, 2, 'team v2', decode(repeat('04', 32), 'hex'), '{}');`,
  );
  // Every project but the source installs listing 1; the install is agent 1 of the project that installs. Three projects install the team.
  out.push(
    `INSERT INTO elitea_marketplace.installs (project_id, entity_kind, entity_id, listing_id, version_id, digest, mode, installed_by)
SELECT p, 'agent', 1, 1, ${2 * A} + 2, decode(md5('1-2') || md5('2-1'), 'hex'), 'install', 1 FROM generate_series(1, ${P}) p WHERE p <> 2;`,
  );
  out.push(
    `INSERT INTO elitea_marketplace.installs (project_id, entity_kind, entity_id, listing_id, version_id, digest, mode, installed_by)
SELECT p, 'team', p, ${L + 2}, 2, decode(repeat('04', 32), 'hex'), 'install', 1 FROM generate_series(1, ${P}) p WHERE p <= 3;`,
  );
  out.push(
    `INSERT INTO elitea_marketplace.listing_feedback (listing_id, version_id, kind, rating, author_kind, author_user_id, project_id) SELECT 1, ${2 * A + 1}, 'review', 5, 'person', p, p FROM generate_series(1, LEAST(${P}, 3)) p;`,
  );
  // Runs: one open, one paused, one ended, for every project. The input bundle of a run is its project's.
  out.push(
    `INSERT INTO elitea_runtime.input_bundles (input_bundle_id, immutable_version, media_type, resource_project_id, manifest_digest, manifest_size, manifest_bytes, created_by)
SELECT 'bundle-' || p, '1', 'application/x-protobuf', p, ${ZERO32}, 1, '\\x00', 'u' FROM generate_series(1, ${P}) p;`,
  );
  out.push(
    `INSERT INTO elitea_runtime.input_bundle_entries (input_bundle_id, entry_id, entry_version, semantic_role, media_type, content_digest, content_size, content_reference, classification, required_grant_audience, content_bytes)
SELECT 'bundle-' || p, 'e', '1', 'request', 'application/json', ${ZERO32}, 1, 'inline', 'internal', 'agent', '\\x00' FROM generate_series(1, ${P}) p;`,
  );
  out.push(
    `INSERT INTO elitea_runtime.execution_jobs (execution_id, generation, command_id, tenant_id, resource_project_id, projection_project_id, actor_id, principal_ref, capability_id, capability_version, input_bundle_id, request_digest, idempotency_scope, idempotency_key, state, desired_state)
SELECT 'exec-' || p || '-' || k.name, 1, 'cmd-' || p || '-' || k.name, p::text, p, p, '1', 'p', 'agent.execute.application.v1', '1', 'bundle-' || p, ${ZERO32}, p || '/1/' || k.ord, 'k-' || p || '-' || k.name,
       'RUNNING', CASE WHEN k.name = 'paused' THEN 'SUSPENDED' ELSE 'RUNNING' END
  FROM generate_series(1, ${P}) p, (VALUES ('open', 1), ('paused', 2), ('done', 3)) AS k(name, ord);`,
  );
  out.push(`UPDATE elitea_runtime.execution_jobs SET state = 'SUCCEEDED' WHERE execution_id LIKE 'exec-%-done';`);
  out.push(
    `INSERT INTO elitea_runtime.agent_execution_jobs (execution_id, generation, capability_id, input_bundle_id, request_entry_id, client_stream_id, client_message_id, client_execution_generation, sio_event, application_id)
SELECT execution_id, 1, capability_id, input_bundle_id, 'e', 's', 'm-' || execution_id, '1', 'chat_predict', 1 FROM elitea_runtime.execution_jobs;`,
  );
  out.push(
    `INSERT INTO public.pipeline_runs (execution_id, project_id, application_id, version_id, conversation_uuid, origin) SELECT 'run-' || p, p::text, 1, 2, 'c', CASE WHEN p % 2 = 0 THEN 'Webhook' ELSE 'Schedule' END FROM generate_series(1, ${P}) p;`,
  );
  // Holds on projects and on agents, old audit rows, counters of the security rules, the ledger.
  const held = Math.min(P, 4);
  out.push(
    `INSERT INTO elitea_runtime.legal_holds (scope, project_id, agent_id, reason, created_by) SELECT 'project', p, NULL, 'case ' || p, 1 FROM generate_series(1, ${held}) p;`,
  );
  out.push(
    `INSERT INTO elitea_runtime.legal_holds (scope, project_id, agent_id, reason, created_by) SELECT 'agent', p, 1, 'agent case ' || p, 1 FROM generate_series(1, ${held}) p;`,
  );
  out.push(
    `INSERT INTO centry.audit_events (event_type, action, project_id) SELECT 'api', 'GET /projects/' || p || '/agents/' || g, p FROM generate_series(1, ${P}) p, generate_series(1, 5) g;`,
  );
  out.push(
    `INSERT INTO elitea_runtime.security_signal_counters (rule_id, group_key, member_id, project_id, first_seen, last_seen, event_id) SELECT 'rule-a', md5(p::text) || md5(p::text), 'm1', p, now(), now(), gen_random_uuid() FROM generate_series(1, ${P}) p;`,
  );
  out.push(
    `INSERT INTO gateway.llm_budget_accumulators (project_id, scope, scope_id, period_start, period_end, accumulated_cost)
SELECT p, 'project', p::text, date_trunc('month', now()), date_trunc('month', now()) + interval '1 month', p * 0.5 FROM generate_series(1, ${P}) p;`,
  );
  out.push(
    `INSERT INTO gateway.llm_budget_accumulators (project_id, scope, scope_id, period_start, period_end, accumulated_cost)
SELECT p, 'user', p || ':1', date_trunc('month', now()), date_trunc('month', now()) + interval '1 month', 0.25 FROM generate_series(1, ${P}) p;`,
  );
  // Notifications, platform settings, vault rows, evidence of credentials, pins of the catalogue.
  out.push(
    `INSERT INTO centry.notifications (uuid, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
SELECT gen_random_uuid(), false, p, 1, jsonb_build_object('application_id', 1, 'project_id', p), 'chat_mention', now(), now() FROM generate_series(1, ${P}) p;`,
  );
  out.push(
    `INSERT INTO centry.platform_config (section, key, value) VALUES
  ('support_assistant', 'support_agent_project_id', '2'),
  ('support_assistant', 'support_agent_id', '1'),
  ('governance', 'scope_project_ids', '[1, 2]'),
  ('governance', 'scope_agent_ids', '[1, 2]');`,
  );
  out.push(
    `INSERT INTO centry.secrets_key (id, data) SELECT 'project-' || p, '\\x01'::bytea FROM generate_series(1, ${P}) p UNION ALL SELECT 'admin', '\\x03'::bytea;`,
  );
  out.push(
    `INSERT INTO centry.secrets_data (id, data) SELECT 'project-' || p, '\\x11'::bytea FROM generate_series(1, ${P}) p UNION ALL SELECT 'admin', '\\x13'::bytea;`,
  );
  out.push(
    `INSERT INTO elitea_identity.credential_last_use (kind, credential_id, project_id, last_used_at) SELECT 'toolkit_secret', p || ':API_KEY', p, now() FROM generate_series(1, ${P}) p;`,
  );
  out.push(
    `INSERT INTO centry.social_pins (entity, user_id, entity_id, project_id) SELECT 'application', 1, 1, p FROM generate_series(1, ${P}) p;`,
  );
  return out.join("\n");
}

/** The full seed as one transaction. */
export function seedSql(size) {
  const s = normalize(size);
  const parts = ["BEGIN;"];
  for (let n = 1; n <= s.projects; n++) parts.push(projectSql(n, s));
  parts.push(sharedSql(s));
  // A row of every other kind, in the first two projects, with the same old numbers in both.
  parts.push(kindSeedSql({ projects: Array.from({ length: s.projects }, (_, i) => i + 1), strict: true, transaction: false }));
  parts.push("COMMIT;");
  return parts.join("\n") + "\n";
}

/** SQL that adds projects 2..N (project 1 is made by the shared migrations). */
export function projectsSql(size) {
  const s = normalize(size);
  return (
    `INSERT INTO centry.project (id, name, owner_id, create_success) SELECT g, 'project ' || g, 1, true FROM generate_series(2, ${s.projects}) g;\n` +
    `SELECT create_tenant_schema('p_' || g) FROM generate_series(2, ${s.projects}) g;\n` +
    `UPDATE centry.project SET create_success = true;\n`
  );
}

/** Rows for the agent-state database: one session, its writer and one sandbox receipt per project, as numbers. */
export function agentStateSql(size) {
  const s = normalize(size);
  const key = `p::text, p, p, 'agent.execute.application.v1', 'adk-session.2.0.0.v1', ${ZERO32}, 't' || p, 'a', 'u', 's'`;
  return (
    `INSERT INTO elitea_runtime.agent_session_writers (tenant_id, resource_project_id, projection_project_id, capability_id, session_family, definition_digest, thread_id, app_name, user_id, session_id, writer_claim_id, writer_execution_id, writer_generation, writer_claim_attempt, writer_lease_epoch, writer_claimed_at)\n` +
    `SELECT ${key}, 'c', 'e', 1, 1, 1, now() FROM generate_series(1, ${s.projects}) p;\n` +
    `INSERT INTO elitea_runtime.agent_sessions (tenant_id, resource_project_id, projection_project_id, capability_id, session_family, definition_digest, thread_id, app_name, user_id, session_id)\n` +
    `SELECT ${key} FROM generate_series(1, ${s.projects}) p;\n` +
    `INSERT INTO elitea_runtime.sandbox_jobs (tenant_id, project_id, job_key, request_digest)\n` +
    `SELECT p::text, p, decode(lpad(to_hex(p), 64, '0'), 'hex'), ${ZERO32} FROM generate_series(1, ${s.projects}) p;\n`
  );
}

function parseArgs(argv) {
  const size = {};
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    const match = /^--([a-z]+)$/.exec(arg);
    if (!match || !(match[1] in DEFAULT_SIZE)) throw new Error(`unknown argument ${arg}; the sizes are ${Object.keys(DEFAULT_SIZE).join(", ")}`);
    size[match[1]] = argv[++i];
  }
  return size;
}

if (process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]) {
  try {
    process.stdout.write(seedSql(parseArgs(process.argv.slice(2))));
  } catch (error) {
    process.stderr.write(`${error.message}\n`);
    process.exit(2);
  }
}
