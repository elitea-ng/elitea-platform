// Checks what `loadgen seed` made, against the manifest and against the installation.
//
//   node seed-check.mjs --manifest m.json --users 50 --projects 5 --agents 2 --conversations 3 \
//        [--again m2.json --output run2.txt] [--base-url http://localhost:8080]
//
// - counts, ids (GUIDs), tokens, one conversation list per user, mode 0600;
// - with --again: the second run's manifest is the first run's, and its output
//   says that it made nothing;
// - with --base-url: three users (first, middle, last) are asked, with their own
//   token, how many conversations they hold, and it is the number in the manifest.
//
// Standard library only. It prints no token.

import { readFileSync, statSync } from "node:fs";
import { fileURLToPath } from "node:url";

const GUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

/** @returns {string[]} the problems found in a manifest (empty when it is as expected) */
export function checkManifest(manifest, want) {
  const problems = [];
  const expect = (what, got, wanted) => {
    if (got !== wanted) problems.push(`${what}: ${got}, expected ${wanted}`);
  };
  expect("users", manifest.users?.length, want.users);
  expect("projects", manifest.projects?.length, want.projects);
  expect("agents", manifest.agents?.length, want.agents);
  const seen = new Set();
  for (const p of manifest.projects ?? []) if (!GUID.test(p.id)) problems.push(`project ${p.name}: id is not a GUID`);
  for (const a of manifest.agents ?? []) if (!GUID.test(a.id)) problems.push(`agent ${a.name}: id is not a GUID`);
  for (const u of manifest.users ?? []) {
    for (const [what, id] of [["id", u.id], ["personal_project_id", u.personal_project_id], ["team_project_id", u.team_project_id]]) {
      if (!GUID.test(id ?? "")) problems.push(`user ${u.index}: ${what} is not a GUID`);
    }
    if (!String(u.token ?? "").startsWith("elitea_pat_")) problems.push(`user ${u.index}: no token`);
    expect(`user ${u.index} conversations`, u.conversations?.length, want.conversations);
    for (const c of u.conversations ?? []) {
      if (!GUID.test(c)) problems.push(`user ${u.index}: conversation id is not a GUID`);
      if (seen.has(c)) problems.push(`user ${u.index}: conversation id seen twice`);
      seen.add(c);
    }
  }
  return problems;
}

/** The lines of a run's output that say what it made: `projects: 5 (0 new, 5 already there)`. */
export function madeSomething(output) {
  return output
    .split("\n")
    .filter((line) => /\((\d+) new,/.test(line))
    .filter((line) => Number(/\((\d+) new,/.exec(line)[1]) > 0);
}

function args(argv) {
  const o = {};
  for (let i = 0; i < argv.length; i += 2) o[argv[i].replace(/^--/, "")] = argv[i + 1];
  return o;
}

async function main() {
  const o = args(process.argv.slice(2));
  const want = { users: Number(o.users), projects: Number(o.projects), agents: Number(o.agents), conversations: Number(o.conversations) };
  const manifest = JSON.parse(readFileSync(o.manifest, "utf8"));
  const problems = checkManifest(manifest, want);
  const mode = statSync(o.manifest).mode & 0o777;
  if (mode !== 0o600) problems.push(`manifest mode is ${mode.toString(8)}, expected 600`);

  if (o.again) {
    const again = JSON.parse(readFileSync(o.again, "utf8"));
    if (JSON.stringify(again) !== JSON.stringify(manifest)) problems.push("the second run changed the manifest");
    if (o.output) {
      const made = madeSomething(readFileSync(o.output, "utf8"));
      if (made.length > 0) problems.push(`the second run made something: ${made.join(" | ")}`);
    }
  }

  if (o["base-url"]) {
    const users = manifest.users;
    for (const u of [users[0], users[Math.floor(users.length / 2)], users.at(-1)]) {
      const response = await fetch(`${o["base-url"]}/api/v2/elitea_core/conversations/prompt_lib/${u.personal_project_id}?mine=true&limit=100`, {
        headers: { Authorization: `Bearer ${u.token}` },
      });
      if (!response.ok) {
        problems.push(`user ${u.index}: listing conversations answered ${response.status}`);
        continue;
      }
      const body = await response.json();
      const rows = body.rows ?? body.items ?? [];
      if (rows.length !== want.conversations) problems.push(`user ${u.index}: the installation holds ${rows.length} conversations, the manifest ${want.conversations}`);
    }
  }

  if (problems.length > 0) {
    for (const p of problems) console.error(`seed check: ${p}`);
    process.exit(1);
  }
  console.log(`seed check: ${want.users} users, ${want.projects} projects, ${want.agents} agents, ${want.conversations} conversations each: as expected`);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) await main();
