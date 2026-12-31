import assert from "node:assert/strict";
import test from "node:test";

import { checkManifest, madeSomething } from "./seed-check.mjs";

const guid = (n) => `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`;

function manifest() {
  return {
    projects: [{ id: guid(1), name: "p" }],
    agents: [{ id: guid(2), name: "a" }],
    users: [
      { index: 0, id: guid(3), personal_project_id: guid(4), team_project_id: guid(1), token: "elitea_pat_1_x", conversations: [guid(5), guid(6)] },
    ],
  };
}
const want = { users: 1, projects: 1, agents: 1, conversations: 2 };

test("a correct manifest has no problems", () => {
  assert.deepEqual(checkManifest(manifest(), want), []);
});

test("wrong counts, a number for an id, a missing token and a repeated conversation are found", () => {
  const m = manifest();
  m.users[0].id = "12";
  m.users[0].token = "";
  m.users[0].conversations = [guid(5), guid(5)];
  m.agents = [];
  const problems = checkManifest(m, want).join("\n");
  assert.match(problems, /agents: 0, expected 1/);
  assert.match(problems, /id is not a GUID/);
  assert.match(problems, /no token/);
  assert.match(problems, /seen twice/);
});

test("a run that made nothing is told apart from one that made something", () => {
  assert.deepEqual(madeSomething("projects: 5 (0 new, 5 already there)\nusers: 50 (0 new, 50 already there)\n"), []);
  assert.deepEqual(madeSomething("projects: 5 (0 new, 5 already there)\nusers: 50 (3 new, 47 already there)\n"), [
    "users: 50 (3 new, 47 already there)",
  ]);
});
