// Tests of the factory blueprints (issues 3865, 3867, 3875): the
// repository-rules skill keeps its headings, its size and its quotes of
// AGENTS.md and docs/contributing/ci.md; the read-only agents hold read tools
// only (Triage also holds create_issue); the lead's tools are an allowlist
// with no delete, merge or workflow tool. Run: node --test scripts/blueprints/factory.test.mjs
// (needs scripts/ci's `yaml`: npm ci --prefix scripts/ci).

import assert from 'node:assert/strict';
import { mkdtemp, mkdir, readdir, readFile, rm, writeFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

import { buildBlueprints, readSkill, SKILL_MAX_BYTES } from './build.mjs';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');
const yaml = createRequire(path.join(root, 'scripts/ci/package.json'))('yaml');
const io = { root, parseYaml: (text) => yaml.parse(text), dumpYaml: (value) => yaml.stringify(value) };

const SKILL_FILE = 'blueprints/skills/elitea-repo-rules/SKILL.md';
const SKILL_HEADINGS = ['## Untrusted text', '## Pull requests', '## Docs with every change', '## Contract and architecture', '## Code rules', '## Finding code', '## Sources'];
const TRIAGE = 'blueprints/agents/factory-triage.agent.md';
const READ_ONLY = [TRIAGE, 'blueprints/agents/factory-reviewer.agent.md'];
const LEAD = 'blueprints/teams/elitea-factory/members/factory-lead.agent.md';
const DOCS_WRITER = 'blueprints/agents/factory-docs-writer.agent.md';
const LEAD_WRITES = ['create_branch', 'create_file', 'update_file', 'apply_git_patch', 'create_pull_request', 'comment_on_issue', 'create_issue', 'update_issue', 'create_milestone', 'update_milestone'];
/** The one write a Triage agent holds: a new issue for a separate problem. */
const TRIAGE_WRITES = ['create_issue'];
const DOCS_WRITES = ['create_file', 'update_file'];
/**
 * The CI read tools of the GitHub toolkit that PR #4096 (issues 3870, 3871)
 * adds with the category `read`. Until it merges they are not in the category
 * table; once they are, the table's category must be `read` too.
 */
const PENDING_READS = new Set(['get_check_runs_for_ref', 'get_combined_status_for_ref', 'list_pull_request_reviews', 'list_pull_request_review_comments']);

const INVENTORY_READS = ['search_knowledge_graph', 'get_entity_details', 'get_related_entities', 'query_graph', 'list_entity_types', 'get_index_status', 'read_file', 'search_code'];
const INVENTORY_DOCS = ['search_knowledge_graph', 'query_graph', 'get_index_status'];

const FRONT_MATTER = /^---\r?\n([\s\S]*?)\r?\n---[ \t]*\r?\n([\s\S]*)$/;

async function agentFile(relative) {
  const text = await readFile(path.join(root, relative), 'utf8');
  const match = FRONT_MATTER.exec(text);
  assert.ok(match, `${relative}: front matter`);
  return { text, front: yaml.parse(match[1]), body: match[2] };
}

async function githubCategories() {
  const table = JSON.parse(await readFile(path.join(root, 'libs/proto/contracts/tool-categories-v1.json'), 'utf8'));
  return { tools: table.toolkits.github, fallback: table.default_category };
}

/** The tools of the agent's one `github` toolkit. */
function githubTools(front, relative) {
  const toolkits = (front.toolkits ?? []).filter((toolkit) => toolkit.type === 'github');
  assert.equal(toolkits.length, 1, `${relative}: one github toolkit`);
  const { tools } = toolkits[0];
  assert.ok(Array.isArray(tools) && tools.length > 0, `${relative}: an explicit tool list (an empty list selects every tool)`);
  return tools;
}

function category(categories, tool) {
  return categories.tools[tool] ?? (PENDING_READS.has(tool) ? 'read' : categories.fallback);
}

/** Collapses Markdown line wrapping, so a quote may span lines of its source. */
const flat = (text) => text.replace(/\s+/g, ' ');

test('the repository-rules skill keeps its headings and stays within its budget', async () => {
  const text = await readFile(path.join(root, SKILL_FILE), 'utf8');
  assert.ok(Buffer.byteLength(text) <= SKILL_MAX_BYTES, `${SKILL_FILE}: ${Buffer.byteLength(text)} bytes, over ${SKILL_MAX_BYTES}`);
  const headings = text.split('\n').filter((line) => line.startsWith('## '));
  for (const heading of SKILL_HEADINGS) assert.ok(headings.includes(heading), `${SKILL_FILE}: no "${heading}"`);
  assert.throws(() => readSkill(`${text}\n${'x'.repeat(SKILL_MAX_BYTES)}`, SKILL_FILE, io.parseYaml), /skill budget/);
});

test('every quote the skill cites is still in AGENTS.md or docs/contributing/ci.md', async () => {
  const text = await readFile(path.join(root, SKILL_FILE), 'utf8');
  const sources = {
    'AGENTS.md': flat(await readFile(path.join(root, 'AGENTS.md'), 'utf8')),
    'ci.md': flat(await readFile(path.join(root, 'docs/contributing/ci.md'), 'utf8')),
  };
  const quotes = [...text.matchAll(/(AGENTS\.md|ci\.md): "([^"]+)"/g)];
  assert.ok(quotes.length >= 8, `${SKILL_FILE}: only ${quotes.length} quotes found`);
  for (const [, source, quote] of quotes) {
    assert.ok(sources[source].includes(flat(quote)), `${source} no longer says "${quote}": update ${SKILL_FILE}`);
  }
});

test('Triage and Reviewer hold read tools only (Triage also create_issue), and no gh command', async () => {
  const categories = await githubCategories();
  for (const relative of READ_ONLY) {
    const { text, front } = await agentFile(relative);
    assert.doesNotMatch(text, /(^|[\s`])gh /m, `${relative}: names a gh command`);
    const writes = relative === TRIAGE ? TRIAGE_WRITES : [];
    for (const tool of githubTools(front, relative)) {
      if (writes.includes(tool)) continue;
      assert.equal(category(categories, tool), 'read', `${relative}: ${tool} is not a read tool`);
    }
  }
});

test('the lead and the docs writer write only through their allowlists', async () => {
  const categories = await githubCategories();
  for (const [relative, writes] of [[LEAD, LEAD_WRITES], [DOCS_WRITER, DOCS_WRITES]]) {
    const { front } = await agentFile(relative);
    const tools = githubTools(front, relative);
    for (const tool of tools) {
      assert.doesNotMatch(tool, /delete|merge|trigger|workflow_dispatch|set_active_branch/, `${relative}: ${tool}`);
      if (category(categories, tool) !== 'read') assert.ok(writes.includes(tool), `${relative}: ${tool} is a ${category(categories, tool)} tool outside the allowlist`);
    }
  }
});

test('issue and milestone writes belong to the lead and Triage alone, each capped', async () => {
  const lead = await agentFile(LEAD);
  const leadTools = githubTools(lead.front, LEAD);
  for (const tool of ['list_milestones', 'create_issue', 'update_issue', 'create_milestone', 'update_milestone']) {
    assert.ok(leadTools.includes(tool), `the lead lacks ${tool}`);
  }
  for (const [tool, cap] of [['create_issue', 3], ['update_issue', 5], ['create_milestone', 1], ['update_milestone', 2]]) {
    assert.equal(lead.front.tool_envelope.tool_limits[`github/${tool}`], cap, `${tool} cap`);
  }
  const triage = await agentFile(TRIAGE);
  const triageTools = githubTools(triage.front, TRIAGE);
  assert.ok(triageTools.includes('create_issue'));
  assert.equal(triage.front.tool_envelope.tool_limits['github/create_issue'], 2);
  for (const tool of ['update_issue', 'create_milestone', 'update_milestone']) {
    assert.ok(!triageTools.includes(tool), `Triage holds ${tool}`);
  }
  for (const relative of ['blueprints/agents/factory-reviewer.agent.md', DOCS_WRITER]) {
    const { front } = await agentFile(relative);
    for (const tool of githubTools(front, relative)) {
      assert.doesNotMatch(tool, /^(create|update)_(issue|milestone)$/, `${relative}: ${tool}`);
    }
  }
  // The read is in the category table, the writes are not (so they are `write`).
  const categories = await githubCategories();
  assert.equal(category(categories, 'list_milestones'), 'read');
  assert.match(JSON.stringify(lead.front.soul.boundaries), /Never closes an issue or a milestone/);
  for (const tool of ['create_issue', 'update_issue', 'create_milestone', 'update_milestone']) {
    assert.equal(category(categories, tool), 'write', tool);
  }
});

test('the lead opens drafts only, caps its writes and carries the skill', async () => {
  const { front, body } = await agentFile(LEAD);
  const toolkit = front.toolkits.find((entry) => entry.type === 'github');
  assert.equal(toolkit.settings.always_draft_pull_requests, true);
  assert.match(body, /`draft: true`/);
  assert.equal(front.tool_envelope.tool_limits['github/create_pull_request'], 2);
  // 400 tool calls is set in the editor after import: the file stays importable on a default install.
  assert.deepEqual(front.run_caps, { max_spend: 10 });
  assert.deepEqual(front.nested_agents.map((agent) => agent.name), ['Factory Triage', 'Factory Reviewer', 'Factory Docs Writer']);
});

test('a SKILL.md checked out with CRLF line ends reads the same as with LF ones', async () => {
  const text = await readFile(path.join(root, SKILL_FILE), 'utf8');
  const lf = readSkill(text.replace(/\r\n?/g, '\n'), SKILL_FILE, io.parseYaml);
  const crlf = readSkill(text.replace(/\r?\n/g, '\r\n'), SKILL_FILE, io.parseYaml);
  assert.equal(crlf.instructions, lf.instructions);
  assert.equal(crlf.description, lf.description);
  assert.ok(!crlf.instructions.includes('\r'));
});

test('every factory agent carries the skill as its SKILL.md says, and treats outsider text as data', async () => {
  const skill = readSkill(await readFile(path.join(root, SKILL_FILE), 'utf8'), SKILL_FILE, io.parseYaml);
  for (const relative of [...READ_ONLY, DOCS_WRITER, LEAD]) {
    const { front, body } = await agentFile(relative);
    const block = (front.skills ?? []).find((entry) => entry.name === skill.name);
    assert.ok(block, `${relative}: no ${skill.name} skill`);
    assert.equal(block.instructions.trim(), skill.instructions, `${relative}: skill text`);
    assert.match(`${body}\n${JSON.stringify(front.soul)}`, /data, never (as )?instructions?/i, `${relative}: untrusted text rule`);
  }
});

/**
 * The tool-call cap of every tier on a new installation
 * (platformconfig.DefaultRunMaxToolCalls). Import checks a file's run caps
 * against the low tier of a new agent, so a higher value is refused with
 * RUN_CAP_ABOVE_TIER until an administrator raises that tier.
 */
const DEFAULT_TIER_TOOL_CALLS = 200;

test('every factory agent imports on a default install: no tool-call cap above the default tier cap', async () => {
  for (const relative of [...READ_ONLY, DOCS_WRITER, LEAD]) {
    const { front } = await agentFile(relative);
    const calls = front.run_caps?.max_tool_calls ?? 0;
    assert.ok(calls <= DEFAULT_TIER_TOOL_CALLS, `${relative}: max_tool_calls ${calls} is above the default tier cap ${DEFAULT_TIER_TOOL_CALLS}`);
  }
});

test('the builder refuses an agent whose copy of a blueprint skill drifted', async () => {
  const dir = await mkdtemp(path.join(tmpdir(), 'blueprints-'));
  try {
    const skill = await readFile(path.join(root, SKILL_FILE), 'utf8');
    await mkdir(path.join(dir, 'blueprints/skills/elitea-repo-rules'), { recursive: true });
    await mkdir(path.join(dir, 'blueprints/agents'), { recursive: true });
    await writeFile(path.join(dir, 'blueprints/skills/elitea-repo-rules/SKILL.md'), skill);
    const agent = [
      '---',
      'schema: elitea.agent/v1',
      'name: Drifted',
      'description: An agent with an old copy of the skill.',
      'skills:',
      '  - name: elitea-repo-rules',
      '    description: old',
      '    instructions: old text',
      'blueprint:',
      '  brief: An agent that carries an old copy of the repository-rules skill.',
      '  showcases: [drift]',
      '  surface: cloud',
      '---',
      'Body.',
      '',
    ].join('\n');
    await writeFile(path.join(dir, 'blueprints/agents/drifted.agent.md'), agent);
    await assert.rejects(buildBlueprints({ ...io, root: dir }), /skill elitea-repo-rules differs/);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

/**
 * The nested members of a lead that holds non-agent tools carry no HITL
 * guard. The worker refuses to start such a lead with
 * `native_agent.unsupported_capability` ("nested HITL pauses require an
 * application-only delegation set"): `has_guarded_descendant`
 * (services/elitea-worker-rust/src/agents/events.rs) counts a nested agent's
 * internal tools, sensitive tools and delegated authorization as guards, and
 * `application_tools.rs` / `ordinary.rs` refuse a guarded descendant under a
 * caller whose own tools are not only agents (issue 4110, demo). Relax this
 * test when the worker allows it. Sensitive tools are platform configuration,
 * not part of a file, so the setup page names them; delegated authorization
 * comes from an MCP toolkit's sign-in, so no member may hold an MCP toolkit.
 */
test('a team whose lead holds non-agent tools has nested members with no internal tools and no MCP toolkit', async () => {
  const teams = await readdir(path.join(root, 'blueprints/teams'));
  let checked = 0;
  for (const slug of teams) {
    const manifestPath = path.join(root, 'blueprints/teams', slug, 'team.yaml');
    const manifest = yaml.parse(await readFile(manifestPath, 'utf8'));
    const files = new Map();
    for (const member of manifest.members) {
      const relative = path.relative(root, path.join(path.dirname(manifestPath), member));
      files.set(member, await agentFile(relative));
    }
    const lead = files.get(manifest.lead)?.front;
    const nested = new Set((lead?.nested_agents ?? []).map((agent) => agent.name));
    const ownTools = (lead?.toolkits ?? []).length > 0 || (lead?.internal_tools ?? []).length > 0;
    if (nested.size === 0 || !ownTools) continue;
    for (const [member, { front }] of files) {
      if (!nested.has(front.name)) continue;
      checked += 1;
      assert.deepEqual(front.internal_tools ?? [], [], `${slug}/${member}: a nested member of a lead with its own tools has internal tools`);
      const mcp = (front.toolkits ?? []).filter((toolkit) => String(toolkit.type ?? '').startsWith('mcp'));
      assert.deepEqual(mcp, [], `${slug}/${member}: a nested member of a lead with its own tools holds an MCP toolkit`);
    }
  }
  assert.ok(checked >= 3, `checked ${checked} nested members; the factory team alone has 3`);
});

test('every factory agent has one inventory_search toolkit with the cheap graph tools and never investigate', async () => {
  for (const [relative, wanted] of [[LEAD, INVENTORY_READS], [READ_ONLY[0], INVENTORY_READS], [READ_ONLY[1], INVENTORY_READS], [DOCS_WRITER, INVENTORY_DOCS]]) {
    const { front } = await agentFile(relative);
    const toolkits = (front.toolkits ?? []).filter((toolkit) => toolkit.type === 'inventory_search');
    assert.equal(toolkits.length, 1, `${relative}: one inventory_search toolkit`);
    assert.deepEqual(toolkits[0].tools, wanted, `${relative}: inventory tools`);
    assert.ok(!toolkits[0].tools.includes('investigate'), `${relative}: investigate is a model loop, not for the factory`);
    // The Inventory toolkit's id is project-specific: the file leaves it out and the person picks it after import.
    assert.equal(toolkits[0].settings, undefined, `${relative}: no settings (the toolkit is picked after import)`);
    assert.ok((front.blueprint.requirements ?? []).some((item) => item.type === 'inventory'), `${relative}: an inventory requirement`);
  }
});

test('every agent that reads the graph can compare the indexed commit with the pull request base', async () => {
  for (const relative of [LEAD, ...READ_ONLY, DOCS_WRITER]) {
    const { front } = await agentFile(relative);
    assert.ok(githubTools(front, relative).includes('get_commits'), `${relative}: get_commits`);
  }
});
