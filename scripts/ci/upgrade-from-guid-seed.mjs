// The data of the 9.0.1 start state, and the checks of it after the upgrade (epic 4671).
//
// Everything is made through what a person or a sender can do: the API with the seeded token
// (agent, pipeline, chat, files by a DeepWiki fixture generation, a schedule, a webhook) and SQL only where the API
// cannot reach (a second token, and the rows of the rename tests). `sql(db, text)` and `api(path, init)` are given by
// the leg, so that this file never talks to a cluster by itself.

import { randomBytes, randomUUID } from "node:crypto";

import { columnsSql, parseColumns, patBearer, prepRowSql, RENAME_PREP } from "./upgrade-from-guid-lib.mjs";
import { retry, waitUntil } from "./guid-upgrade-lib.mjs";

export const BUCKET = "wiki-artifacts";
export const WIKI_ID = "acme--e2e-generated--main";
// The fixture of deploy/kind/seed.sql of 9.0.1: the code toolkit that the generation reads.
const CODE_TOOLKIT = "00000000-0000-4000-8000-000000009010";
const PAT_UUID = "4b1d0000-0000-4000-8000-00000000d0c5";
export const PIPELINE_DOCUMENT = `state:
  input:
    type: str
  messages:
    type: list
entry_point: LLM_1
nodes:
  - id: LLM_1
    type: llm
    input:
      - input
    input_mapping:
      system:
        type: fstring
        value: You are a helpful assistant.
      task:
        type: variable
        value: input
    output:
      - messages
    transition: END
`;
export const NO_RUNTIME = "this deployment cannot run pipelines or agents";

const json = (r) => {
  try {
    return JSON.parse(r.body);
  } catch {
    return {};
  }
};
const must2xx = (what, r) => {
  if (r.status < 200 || r.status > 299) throw new Error(`${what} answered ${r.status}: ${String(r.body).slice(0, 300)}`);
  return json(r);
};

/** The default project of the install and the account of the seeded token. */
export function identities(sql) {
  const project = sql("elitea", "SELECT guid::text FROM elitea_audit.guid_number_map WHERE kind = 'project' AND old_number = 1 LIMIT 1");
  const user = sql("elitea", `SELECT user_id::text FROM public.auth_core__token WHERE uuid = '${PAT_UUID}'`);
  if (!/^[0-9a-f-]{36}$/.test(project)) throw new Error(`the first project of the install is not in the mapping table: '${project}'`);
  if (!/^[0-9a-f-]{36}$/.test(user)) throw new Error(`the account of the seeded token is not a GUID: '${user}'`);
  return { project, schema: `p_${project.replaceAll("-", "")}`, user };
}

/** The rows that a person counts, by name; a table the release lacks reads "missing" and fails the comparison. */
export function counts(sql, { schema }) {
  const tables = {
    projects: "centry.project",
    users: "public.auth_core__user",
    tokens: "public.auth_core__token",
    agents: `${schema}.applications`,
    versions: `${schema}.application_versions`,
    conversations: `${schema}.chat_conversations`,
    schedules: `${schema}.pipeline_schedules`,
    webhooks: `${schema}.inbound_webhooks`,
    mapping: "elitea_audit.guid_number_map",
  };
  const out = {};
  for (const [name, table] of Object.entries(tables)) {
    out[name] = sql("elitea", `SELECT CASE WHEN to_regclass('${table}') IS NULL THEN 'missing' ELSE (SELECT count(*)::text FROM ${table}) END`);
  }
  return out;
}

/**
 * A second personal token, with an expiry, made as the server makes one (authsvc/pat_v2.go): the secret is exactly 32 random
 * bytes, the row holds SHA-256 of those bytes, and the bearer holds them as unpadded base64url. (A token cannot mint a
 * token, so the row is written by SQL.) A secret of another length is refused as malformed, so the first try with a longer one
 * read 401.
 */
export function secondToken(sql) {
  const raw = randomBytes(32);
  sql(
    "elitea",
    `INSERT INTO public.auth_core__token (id, uuid, expires, user_id, name, secret_hash)
     SELECT '4b1d0000-0000-4000-8000-00000000d0c6', '4b1d0000-0000-4000-8000-00000000d0c6', now() + interval '1 year', user_id, 'upgrade-probe', sha256(decode('${raw.toString("hex")}', 'hex'))
     FROM public.auth_core__token WHERE uuid = '${PAT_UUID}'`,
  );
  const lookup = sql("elitea", "SELECT lookup_no FROM public.auth_core__token WHERE uuid = '4b1d0000-0000-4000-8000-00000000d0c6'");
  return patBearer(lookup, raw);
}

async function createVersioned(api, project, name, version) {
  const body = must2xx(
    `create ${name}`,
    await api(`/api/v2/elitea_core/applications/prompt_lib/${project}`, { method: "POST", body: JSON.stringify({ name, description: `${name} description`, type: "interface", versions: [version] }) }),
  );
  const id = body.id;
  const versionId = body.version_details?.id;
  if (typeof id !== "string" || typeof versionId !== "string") throw new Error(`create ${name}: no id or version_details.id in ${JSON.stringify(body).slice(0, 200)}`);
  return { id, versionId };
}

/** A DeepWiki fixture generation: pages land in the bucket of the project. */
async function generation(api, project) {
  const invoke = await retry(
    async () => {
      const r = await api(`/api/v2/deepwiki/tools/${project}/wikis/generate_wiki/invoke`, {
        method: "POST",
        body: JSON.stringify({
          configuration: { parameters: { repository: "acme/e2e-generated", branch: "main", llm_model: "gpt-4o-mini", code_toolkit: CODE_TOOLKIT } },
          parameters: { query: "GO", planner_type: "cluster", exclude_tests: true },
        }),
      });
      if (![200, 202].includes(r.status)) throw new Error(`invoke answered ${r.status}`);
      return json(r);
    },
    { tries: 4, delayMs: 10_000 },
  );
  if (!invoke.invocation_id) throw new Error("the invoke answered with no invocation_id");
  await waitUntil(
    async () => {
      const status = json(await api(`/api/v2/deepwiki/invocations/${project}/wikis/generate_wiki/${invoke.invocation_id}`)).status;
      if (["Failed", "Stopped", "Error"].includes(status)) throw new Error(`the generation settled as ${status}`);
      return status === "Completed";
    },
    { timeoutMs: 240_000, everyMs: 2_000, what: "the seeded generation to complete" },
  );
}

/** The keys of the generated pages, as the API lists them. */
export async function wikiKeys(api, project) {
  const r = await api(`/api/v2/artifacts/objects/${project}/${BUCKET}?prefix=${encodeURIComponent(`${WIKI_ID}/`)}&limit=200`);
  const b = json(r);
  return { status: r.status, keys: (b.items ?? b.objects ?? []).map((o) => o.key ?? "") };
}

/** What a sender gets from the webhook address. The sender holds only the secret; it has no session. */
export async function deliver(base, webhook, payload = { event: "upgrade-probe" }) {
  const res = await fetch(`${base}/api/v2/hooks/${webhook.id}`, { method: "POST", headers: { Authorization: `Bearer ${webhook.secret}`, "Content-Type": "application/json" }, body: JSON.stringify(payload) });
  return { status: res.status, body: await res.text() };
}

export const NOT_STARTED = "the run could not be started";

/**
 * Whether the secret was accepted. 202 and 204: yes, and a run started. 503 with "the run could not be started" (or the sentence of a
 * deployment without a runtime): the secret was accepted and no worker is there to run it, which is the kind stack. 401 is the refusal.
 * `ran` says which of the two it was, so that a report never calls a 503 a run.
 */
export const accepted = (r) => [202, 204].includes(r.status) || (r.status === 503 && (r.body.includes(NOT_STARTED) || r.body.includes(NO_RUNTIME)));
export const ran = (r) => [202, 204].includes(r.status);

/** The rows that the rename tests need (T3, T4, T1), written into the 9.0.1 database. Returns what was made and the errors. */
export function prepareRenameRows(sql, { project, user, origin }) {
  const made = [];
  const errors = [];
  for (const group of RENAME_PREP) {
    for (const row of group.rows) {
      const columns = parseColumns(sql("elitea", columnsSql(row.table)));
      const built = prepRowSql(row, columns, { origin, project: `'${project}'::uuid`, userExpr: `'${user}'::uuid` });
      if (built.error) {
        errors.push(`${group.test}: ${built.error}`);
        continue;
      }
      try {
        sql("elitea", built.sql);
        made.push({ test: group.test, table: row.table, marker: row.marker });
      } catch (e) {
        errors.push(`${group.test}: ${row.table}: ${e.message.slice(0, 200)}`);
      }
    }
  }
  return { made, errors };
}

/** How many rows each prepared marker finds now. */
export function preparedCounts(sql, made) {
  return made.map((m) => ({ ...m, count: Number(sql("elitea", `SELECT count(*) FROM ${m.table} WHERE ${m.marker}`)) }));
}

/** Audit rows that name a console route, after a request that makes one: the seeded token asks for the administration list of tokens. */
async function auditConsoleRows(sql, api) {
  const asked = await api("/api/v2/admin/access/tokens");
  const rows = Number(sql("elitea", "SELECT count(*) FROM centry.audit_events WHERE http_route LIKE '%/admin/%' OR action LIKE '% /api/v2/admin/%'"));
  return { status: asked.status, rows };
}

/**
 * Makes the data of the start state through the API of the 9.0.1 release. Throws on a refusal, so that a seed that went out
 * of date fails here and not three checks later. Returns what the checks after the upgrade need.
 */
export async function seedGuidRelease({ sql, api, origin, report }) {
  const ids = identities(sql);
  const { project } = ids;
  const meta = { step_limit: 25, internal_tools: [] };
  const agent = await createVersioned(api, project, "upgrade agent", { name: "base", agent_type: "openai", instructions: "Answer briefly.", conversation_starters: [], variables: [], meta });
  const pipeline = await createVersioned(api, project, "upgrade pipeline", { name: "base", agent_type: "pipeline", instructions: PIPELINE_DOCUMENT, conversation_starters: [], variables: [], meta });
  const chat = must2xx("create a chat", await api(`/api/v2/elitea_core/conversations/prompt_lib/${project}`, { method: "POST", body: JSON.stringify({ name: "upgrade chat", is_private: true, client_request_id: randomUUID(), participants: [] }) }));
  const hook = must2xx(
    "create a webhook",
    await api(`/api/v2/projects/${project}/application_versions/${agent.versionId}/inbound_webhooks`, { method: "POST", body: JSON.stringify({ name: "upgrade hook", type: "custom", auth_mode: "token" }) }),
  );
  if (typeof hook.id !== "string" || typeof hook.secret !== "string") throw new Error(`the webhook answer has no id or secret: ${Object.keys(hook).join(", ")}`);
  must2xx("save a schedule", await api(`/api/v2/pipeline_schedules/prompt_lib/${project}/${pipeline.versionId}`, { method: "PUT", body: JSON.stringify({ cron: "*/5 * * * *", active: true, input: "upgrade probe" }) }));
  await generation(api, project);

  const probe = secondToken(sql);
  const prep = prepareRenameRows(sql, { project, user: ids.user, origin });
  const audit = await auditConsoleRows(sql, api);
  const files = await wikiKeys(api, project);
  report.check("seed: an agent, a pipeline and a chat were made", Boolean(agent.id && pipeline.id && chat.id), `chat ${chat.id ?? "?"}`);
  report.check("seed: the files of a generation are in the bucket", files.status === 200 && files.keys.length > 0, `${files.status}, ${files.keys.length} keys`);
  report.check("seed: the rows of the rename tests were written", prep.errors.length === 0 && prep.made.length >= 4, `${prep.made.length} rows; ${prep.errors.join("; ")}`);
  if (audit.rows > 0) report.pass("seed: an audit row with a console route exists (T5)", `${audit.rows} rows, the request answered ${audit.status}`);
  else report.skip("seed: an audit row with a console route (T5)", `the request answered ${audit.status} and no row names a console route; the rename PR makes one with its saved administrator session`);
  return { ...ids, agent, pipeline, chat: chat.id, webhook: hook, probeBearer: probe, files: files.keys, prep: prep.made };
}
