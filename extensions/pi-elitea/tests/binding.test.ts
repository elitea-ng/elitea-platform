import assert from "node:assert/strict";
import { mkdir, mkdtemp, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { parseBinding, readBinding, repositoryRoot } from "../src/core/binding.ts";
import { registerTools } from "../src/tools.ts";
import { startElitea, PROJECT, type FakeElitea } from "./support/elitea.ts";
import { makePi, until, withAgentDir, type FakePi } from "./support/pi.ts";
import { json } from "./support/stub.ts";
import { FOURTH_PROJECT, PROJECT_LIST, THIRD_PROJECT, USER } from "./support/ids.ts";

const TEAM = THIRD_PROJECT;
const SUSPENDED = FOURTH_PROJECT;
const UNKNOWN = "6f1c2d3e-4a5b-4c6d-8e7f-901234567890";

async function repo(body: (cwd: string) => Promise<void>) {
  const base = await mkdtemp(join(tmpdir(), "pi-elitea-bind-"));
  try {
    await mkdir(join(base, ".git"));
    await mkdir(join(base, "pkg", "src"), { recursive: true });
    await body(base);
  } finally {
    await rm(base, { recursive: true, force: true });
  }
}
const bind = (cwd: string, content: unknown) => mkdir(join(cwd, ".elitea"), { recursive: true }).then(() => writeFile(join(cwd, ".elitea", "project.json"), typeof content === "string" ? content : JSON.stringify(content)));

test("format: a GUID project id is kept, in lower case", () => {
  const guid = "3f2b8c1e-5a47-4d6b-9e0f-1c2d3e4f5a6b";
  assert.equal(parseBinding(`{"version":1,"project_id":"${guid.toUpperCase()}"}`), guid);
});

test("format: version 1 and a GUID project id; anything else is named", () => {
  assert.equal(parseBinding(`{"version":1,"project_id":"${PROJECT}"}`), PROJECT);
  assert.equal(parseBinding(`{"version":1,"project_id":"${PROJECT}","origin":"https://evil.example","name":"x"}`), PROJECT);
  for (const bad of ["{", "[]", `{"project_id":"${PROJECT}"}`, `{"version":2,"project_id":"${PROJECT}"}`, '{"version":1,"project_id":0}', '{"version":1,"project_id":1.5}', '{"version":1,"project_id":"not-a-guid"}', '{"version":1}']) {
    assert.throws(() => parseBinding(bad), /./, bad);
  }
});

test("format: a project named by an old number says so and how to choose again, and is never used", () => {
  for (const old of ['{"version":1,"project_id":42}', '{"version":1,"project_id":"42"}']) {
    assert.throws(() => parseBinding(old), /old project number.*Choose the project again.*GUID/, old);
  }
});

test("file: found from a subdirectory up to the repository root; a link, a directory or a big file is not read", async () => {
  await repo(async (cwd) => {
    assert.equal(await readBinding(join(cwd, "pkg", "src")), null);
    await bind(cwd, { version: 1, project_id: PROJECT });
    assert.equal(await repositoryRoot(join(cwd, "pkg", "src")), cwd);
    assert.equal((await readBinding(join(cwd, "pkg", "src")))?.projectId, PROJECT);
    await assert.doesNotReject(readBinding(cwd));
    await writeFile(join(cwd, ".elitea", "project.json"), `{"version":1,"project_id":"${PROJECT}","pad":"${"x".repeat(5000)}"}`);
    await assert.rejects(readBinding(cwd), /larger than/);
    await rm(join(cwd, ".elitea", "project.json"));
    await writeFile(join(cwd, "real.json"), `{"version":1,"project_id":"${PROJECT}"}`);
    await symlink(join(cwd, "real.json"), join(cwd, ".elitea", "project.json"));
    await assert.rejects(readBinding(cwd), /link/);
    await rm(join(cwd, ".elitea"), { recursive: true });
    await symlink(tmpdir(), join(cwd, ".elitea"));
    await assert.rejects(readBinding(cwd), /link/);
  });
});

/** A deployment with a personal, a team and a suspended project; `cwd` is the repository. */
async function scene(options: { trusted?: boolean; flags?: Record<string, string>; hasUI?: boolean }, body: (s: { h: FakePi; elitea: FakeElitea; cwd: string; dir: string }) => Promise<void>) {
  const elitea = await startElitea();
  const rows = [
    { id: PROJECT, name: "Personal", suspended: false }, { id: TEAM, name: "Team", suspended: false }, { id: SUSPENDED, name: "Old", suspended: true },
  ].map((p) => ({ ...p, owner_id: USER, plugins: [], keycloak_groups: {}, create_success: true, groups: [] }));
  elitea.intercept = (req, res) => (req.url === `/api/v2${PROJECT_LIST}` ? (json(res, 200, rows), true) : false);
  try {
    await withAgentDir(elitea.origin, async (dir) => {
      await repo(async (cwd) => {
        const h = makePi({ cwd, trusted: options.trusted, flags: options.flags, hasUI: options.hasUI });
        registerTools(h.pi, () => dir);
        await body({ h, elitea, cwd, dir });
      });
    });
  } finally {
    await elitea.close();
  }
}
const lastProject = (elitea: FakeElitea) => {
  const hit = [...elitea.requests].reverse().find((r) => r.url.includes("/elitea_core/applications/prompt_lib/"));
  return /prompt_lib\/([0-9a-f-]{36})/.exec(hit?.url ?? "")?.[1];
};
const list = (h: FakePi) => h.call("elitea_list_agents", {});

test("layers: the flag wins over the binding, the binding over the saved choice, the saved choice over the personal project", async () => {
  await scene({}, async ({ h, elitea, cwd, dir }) => {
    await list(h);
    assert.equal(lastProject(elitea), PROJECT);
  });
  await scene({}, async ({ h, elitea, cwd, dir }) => {
    await mkdir(dir, { recursive: true });
    await mkdir(join(dir, "extensions", "pi-elitea"), { recursive: true });
    await writeFile(join(dir, "extensions", "pi-elitea", "projects.json"), JSON.stringify({ origin: elitea.origin, userId: USER, selectedProjectId: SUSPENDED }));
    await list(h);
    assert.equal(lastProject(elitea), PROJECT, "a suspended saved choice is not used");
  });
  await scene({}, async ({ h, elitea, cwd, dir }) => {
    await mkdir(join(dir, "extensions", "pi-elitea"), { recursive: true });
    await writeFile(join(dir, "extensions", "pi-elitea", "projects.json"), JSON.stringify({ origin: elitea.origin, userId: USER, selectedProjectId: PROJECT }));
    await bind(cwd, { version: 1, project_id: TEAM });
    await list(h);
    assert.equal(lastProject(elitea), TEAM);
    assert.match(await h.run("elitea-project"), new RegExp(`Using #${TEAM} Team: .*\\.elitea/project\\.json`));
  });
  await scene({ flags: { "elitea-project": String(PROJECT) } }, async ({ h, elitea, cwd }) => {
    await bind(cwd, { version: 1, project_id: TEAM });
    await list(h);
    assert.equal(lastProject(elitea), PROJECT);
    assert.match(await h.run("elitea-project"), /--elitea-project/);
  });
});

test("trust: the binding file is not read while Pi does not trust the project", async () => {
  await scene({ trusted: false }, async ({ h, elitea, cwd }) => {
    await bind(cwd, { version: 1, project_id: TEAM });
    await list(h);
    assert.equal(lastProject(elitea), PROJECT);
  });
});

test("refusals: a project the person cannot use, a broken file and a bad flag stop the tools instead of using another project", async () => {
  await scene({}, async ({ h, elitea, cwd }) => {
    await bind(cwd, { version: 1, project_id: UNKNOWN });
    const unknown = await list(h);
    assert.equal(unknown.isError, true);
    assert.match(unknown.content[0]?.text ?? "", new RegExp(`project\\.json names project ${UNKNOWN}, which is not one of your projects`));
    await bind(cwd, { version: 1, project_id: SUSPENDED });
    assert.match((await list(h)).content[0]?.text ?? "", /suspended/);
    await bind(cwd, "{not json");
    assert.match((await list(h)).content[0]?.text ?? "", /project\.json is not valid JSON/);
    assert.equal(elitea.requests.filter((r) => r.url.includes("/elitea_core/applications/")).length, 0);
  });
  await scene({ flags: { "elitea-project": "abc" } }, async ({ h }) => {
    assert.match((await list(h)).content[0]?.text ?? "", /--elitea-project needs a project id/);
  });
  await scene({ flags: { "elitea-project": "7" } }, async ({ h, elitea }) => {
    const refused = await list(h);
    assert.equal(refused.isError, true);
    assert.match(refused.content[0]?.text ?? "", /--elitea-project 7 is an old project number.*Choose the project again/);
    assert.equal(elitea.requests.filter((r) => r.url.includes("/elitea_core/applications/")).length, 0, "no other project stands in for it");
  });
  await scene({}, async ({ h, elitea, cwd }) => {
    await bind(cwd, { version: 1, project_id: 7 });
    const refused = await list(h);
    assert.equal(refused.isError, true);
    assert.match(refused.content[0]?.text ?? "", /project\.json "project_id" is an old project number.*Choose the project again/);
    assert.equal(elitea.requests.filter((r) => r.url.includes("/elitea_core/applications/")).length, 0);
  });
});

test("saved choice: a project saved as an old number is not replaced by another; choosing again repairs it", async () => {
  await scene({}, async ({ h, elitea, dir }) => {
    await mkdir(join(dir, "extensions", "pi-elitea"), { recursive: true });
    await writeFile(join(dir, "extensions", "pi-elitea", "projects.json"), JSON.stringify({ origin: elitea.origin, userId: "42", selectedProjectId: 5 }));
    const refused = await list(h);
    assert.equal(refused.isError, true);
    assert.match(refused.content[0]?.text ?? "", /saved project choice names a project by an old number.*\/elitea-project switch <project-id>/);
    assert.equal(elitea.requests.filter((r) => r.url.includes("/elitea_core/applications/")).length, 0, "no other project stands in for it");
    assert.match(await h.run("elitea-project", "switch 5"), /old project number/);
    await h.run("elitea-project", `switch ${TEAM}`);
    assert.equal(JSON.parse(await readFile(join(dir, "extensions", "pi-elitea", "projects.json"), "utf8")).selectedProjectId, TEAM);
    await list(h);
    assert.equal(lastProject(elitea), TEAM);
  });
});

test("an address in the file changes nothing: no request goes to it, and the deployment stays the configured one", async () => {
  await scene({}, async ({ h, elitea, cwd }) => {
    await bind(cwd, { version: 1, project_id: TEAM, origin: "http://127.0.0.1:1", server: "http://127.0.0.1:1", issuer: "http://127.0.0.1:1", authorization_endpoint: "http://127.0.0.1:1/x" });
    await list(h);
    assert.equal(lastProject(elitea), TEAM);
    assert.ok(elitea.requests.length > 0);
  });
});

test("switch: with a binding the switch is for this session and the saved choice is left alone", async () => {
  await scene({}, async ({ h, elitea, cwd, dir }) => {
    await bind(cwd, { version: 1, project_id: TEAM });
    await list(h);
    const note = await h.run("elitea-project", `switch ${PROJECT}`);
    assert.match(note, /for this session/);
    await list(h);
    assert.equal(lastProject(elitea), PROJECT);
    await assert.rejects(readFile(join(dir, "extensions", "pi-elitea", "projects.json"), "utf8"));
  });
  await scene({}, async ({ h, dir }) => {
    await h.run("elitea-project", `switch ${TEAM}`);
    assert.match(await readFile(join(dir, "extensions", "pi-elitea", "projects.json"), "utf8"), new RegExp(`"selectedProjectId": "${TEAM}"`));
  });
});

test("footer: a binding is named", async () => {
  await scene({}, async ({ h, cwd }) => {
    await bind(cwd, { version: 1, project_id: TEAM });
    await h.emit("session_start", { type: "session_start", reason: "startup" });
    await until(() => h.status.get("elitea") !== undefined, "footer");
    assert.equal(h.status.get("elitea"), "Elitea: Team (repository)");
  });
});

test("bind: writes the file after the person agrees, and not otherwise", async () => {
  await scene({}, async ({ h, cwd }) => {
    h.answers.push("no");
    await h.run("elitea-project", `bind ${TEAM}`);
    await assert.rejects(readFile(join(cwd, ".elitea", "project.json"), "utf8"));
    assert.match(h.dialogs[0]?.title ?? "", /Bind this repository/);
    assert.match(h.dialogs[0]?.title ?? "", new RegExp(`project ${TEAM} \\(Team\\)`));
    h.answers.push("yes");
    await h.run("elitea-project", `bind ${TEAM}`);
    assert.deepEqual(JSON.parse(await readFile(join(cwd, ".elitea", "project.json"), "utf8")), { version: 1, project_id: TEAM });
    await h.run("elitea-project", "bind 999");
    assert.match(h.notes.at(-1) ?? "", /Usage/);
  });
  await scene({ hasUI: false }, async ({ h, cwd }) => {
    await h.run("elitea-project", `bind ${TEAM}`);
    assert.match(h.notes.at(-1) ?? "", /cannot ask/);
    await assert.rejects(readFile(join(cwd, ".elitea", "project.json"), "utf8"));
  });
});

test("repair: a broken binding file does not stop show, bind and switch, and a later switch is saved", async () => {
  await scene({}, async ({ h, cwd }) => {
    await bind(cwd, '{"version":2}');
    const shown = await h.run("elitea-project");
    assert.match(shown, /project\.json must have "version": 1/);
    assert.ok(shown.includes(`#${TEAM} Team`));
    const switched = await h.run("elitea-project", `switch ${TEAM}`);
    assert.match(switched, /for this session/);
    // Repair it with bind.
    h.answers.push("yes");
    await h.run("elitea-project", `bind ${TEAM}`);
    assert.deepEqual(JSON.parse(await readFile(join(cwd, ".elitea", "project.json"), "utf8")), { version: 1, project_id: TEAM });
    // The footer tells a broken file from a failing server.
    await rm(join(cwd, ".elitea"), { recursive: true });
    await bind(cwd, "{");
    await h.emit("session_start", { type: "session_start", reason: "startup" });
    await until(() => h.status.get("elitea")?.includes("not usable") === true, "footer");
    assert.match(h.notes.at(-1) ?? "", /not valid JSON/);
  });
  await scene({}, async ({ h, cwd, dir }) => {
    await bind(cwd, { version: 1, project_id: TEAM });
    await h.run("elitea-project", `switch ${PROJECT}`);
    // The binding goes away; the next switch is the person's saved choice and wins over the earlier session pick.
    await rm(join(cwd, ".elitea"), { recursive: true });
    await h.run("elitea-project", `switch ${TEAM}`);
    assert.match(await readFile(join(dir, "extensions", "pi-elitea", "projects.json"), "utf8"), new RegExp(`"selectedProjectId": "${TEAM}"`));
    assert.match(await h.run("elitea-project"), new RegExp(`Using #${TEAM} Team: your saved choice`));
  });
});
