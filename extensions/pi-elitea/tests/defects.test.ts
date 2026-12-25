/** Regression tests for defects of the shipped extension; each one fails on 0.2.0. */
import assert from "node:assert/strict";
import { readFile, stat, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { ApiClient, ApiError, apiErrorFrom, boundedText, errorText } from "../src/core/api.ts";
import { formatDevices } from "../src/account.ts";
import { createExtension, readEliteaConfig } from "../src/extension.ts";
import { ProjectResolver } from "../src/core/projects.ts";
import { registerTools } from "../src/tools.ts";
import { PROJECT, TOKEN, startElitea, type FakeElitea } from "./support/elitea.ts";
import { makePi, until, withAgentDir } from "./support/pi.ts";
import { json } from "./support/stub.ts";
import { OTHER_PROJECT, PROJECT_LIST, USER } from "./support/ids.ts";

async function withServer(body: (elitea: FakeElitea, dir: string) => Promise<void>) {
  const elitea = await startElitea();
  try {
    await withAgentDir(elitea.origin, (dir) => body(elitea, dir));
  } finally {
    await elitea.close();
  }
}

test("errors: the nested 401 envelope is readable (was: [object Object])", () => {
  // internal/api/middleware/auth_test.go wantBody.
  const error = apiErrorFrom(401, '{"error":{"message":"missing authorization header","type":"authentication_error","code":"no_credential"}}');
  assert.equal(error.kind, "unauthenticated");
  assert.equal(error.code, "no_credential");
  assert.match(errorText(error), /Not signed in \(401 missing authorization header \(no_credential\)\)/);
});

test("errors: 409 and 422 say that the request does not fit now (was: Server error)", () => {
  // internal/api/v2/agentexecution/interrupts.go: {error, message, retryable}.
  const error = apiErrorFrom(409, '{"error":"interrupt_action_not_allowed","message":"This action is not offered.","retryable":false}');
  assert.equal(error.code, "interrupt_action_not_allowed");
  assert.match(errorText(error), /^Not possible now \(409 This action is not offered/);
  assert.equal(apiErrorFrom(422, "{}").kind, "conflict");
});

test("output: text from the server cannot send control sequences to the terminal", () => {
  assert.ok(!boundedText("a\u009b2Jb\u202ec").includes("\u009b"));
  assert.ok(!formatDevices([{ id: "1", device_name: "x\u001b[2J" }]).includes("\u001b"));
  assert.ok(!errorText(new ApiError("server", apiErrorFrom(500, "\u001b]0;x\u0007").message)).includes("\u001b"));
});

const listClient = (state: { personal: string; profileUp: boolean }) => ({
  async get(path: string) {
    if (path === PROJECT_LIST) return [{ id: OTHER_PROJECT, name: "Shared" }, { id: PROJECT, name: "Personal" }];
    if (!state.profileUp) throw new ApiError("server", "down", 500);
    return { id: USER, personal_project_id: state.personal };
  },
}) as unknown as ApiClient;

test("projects: a default is not saved, so a personal project made later is used (was: the first project stuck)", async () => {
  await withAgentDir(null, async (dir) => {
    const state = { personal: "", profileUp: true };
    const make = () => new ProjectResolver(() => listClient(state), dir, "https://e.example.com", { retryDelayMs: 1 });
    assert.equal((await make().resolve()).project?.id, OTHER_PROJECT);
    state.personal = PROJECT;
    assert.equal((await make().resolve()).project?.id, PROJECT);
  });
});

test("projects: a switch while the profile cannot be read does not damage the saved choice", async () => {
  await withAgentDir(null, async (dir) => {
    const state = { personal: PROJECT, profileUp: true };
    const make = () => new ProjectResolver(() => listClient(state), dir, "https://e.example.com");
    await make().switch(OTHER_PROJECT);
    state.profileUp = false;
    assert.equal((await make().switch(PROJECT))?.id, PROJECT);
    state.profileUp = true;
    assert.equal((await make().resolve()).project?.id, OTHER_PROJECT);
  });
});

test("models: an address in the model list is ignored; the bearer goes to the configured gateway only", async () => {
  await withServer(async (elitea, dir) => {
    elitea.intercept = (req, res) => {
      if (!req.url.startsWith("/llm/v1/models")) return false;
      json(res, 200, { object: "list", data: [{ id: "m", object: "model", baseUrl: "https://elsewhere.example.com" }] });
      return true;
    };
    const extension = createExtension({ getAgentDir: () => dir });
    const [model] = await extension.refreshModels({ allowNetwork: true, publish: async () => true, credential: { type: "api_key", key: TOKEN } } as never);
    assert.equal(model.baseUrl, `${elitea.origin}/llm/v1`);
  });
});

test("login: an origin typed at the prompt is kept for the next session (was: 'No deployment configured' after sign-in)", async () => {
  await withServer(async (elitea) => {
    await withAgentDir(null, async (dir) => {
      const prompts = [`${elitea.origin}/`, "elitea_pat_example"];
      await createExtension({ getAgentDir: () => dir }).login({ onPrompt: async () => prompts.shift() ?? "", onAuth() {} } as never);
      assert.equal((await readEliteaConfig(dir)).origin, elitea.origin);
      const file = join(dir, "extensions", "pi-elitea", "deployment.json");
      assert.equal((await stat(file)).mode & 0o777, 0o600);
      assert.ok(!(await readFile(file, "utf8")).includes("elitea_pat"));
      // A configured deployment wins over the typed one.
      await writeFile(join(dir, "models.json"), JSON.stringify({ providers: { elitea: { baseUrl: "https://file.example.com/llm/v1" } } }));
      assert.equal((await readEliteaConfig(dir)).origin, "https://file.example.com");
    });
  });
});

test("login: something that is not an address is refused and not kept", async () => {
  await withAgentDir(null, async (dir) => {
    const extension = createExtension({ getAgentDir: () => dir });
    await assert.rejects(() => extension.login({ onPrompt: async () => "elitea", onAuth() {} } as never), /must be an address/);
    assert.equal((await readEliteaConfig(dir)).origin, undefined);
  });
});

test("mcp: a trailing slash in ELITEA_ORIGIN gives a correct address (was: //app/7/mcp)", async () => {
  await withServer(async (elitea, dir) => {
    process.env.ELITEA_ORIGIN = `${elitea.origin}/`;
    const h = makePi();
    registerTools(h.pi, () => dir);
    await h.emit("session_start");
    await until(() => h.mcp.length > 0);
    assert.deepEqual(h.mcp, [`${elitea.origin}/app/${PROJECT}/mcp`]);
  });
});

test("mcp: a sign-in after the session started registers the server at the next turn", async () => {
  await withServer(async (elitea, dir) => {
    const h = makePi();
    h.token = null;
    registerTools(h.pi, () => dir);
    await h.emit("session_start");
    await until(() => (h.status.get("elitea") ?? "").includes("signed out"));
    h.token = TOKEN;
    await h.emit("agent_start");
    await until(() => h.mcp.length > 0);
    assert.equal(h.status.get("elitea"), "Elitea: Personal");
  });
});

test("status: a signed-out person still sees the deployment and the sign-in hint (was: only the error)", async () => {
  await withServer(async (elitea, dir) => {
    const h = makePi();
    h.token = null;
    registerTools(h.pi, () => dir);
    const text = await h.run("elitea-status");
    assert.ok(text.includes(`Origin: ${elitea.origin}`));
    assert.match(text, /Signed in: no — run \/login elitea/);
    assert.match(text, /Project: Not signed in/);
  });
});

test("tools: the tool call's own signal cancels its request", async () => {
  await withServer(async (elitea, dir) => {
    const h = makePi();
    registerTools(h.pi, () => dir);
    elitea.intercept = (req) => req.url.includes("/budget"); // never answered
    const controller = new AbortController();
    setTimeout(() => controller.abort(), 100);
    const from = Date.now();
    assert.equal((await h.call("elitea_get_budget", {}, controller.signal)).isError, true);
    assert.ok(Date.now() - from < 3_000);
  });
});

test("origin: a wrong ELITEA_ORIGIN is an error, not another deployment (its token would go there)", async () => {
  const elitea = await startElitea({ frames: [] });
  try {
    await withAgentDir(elitea.origin, async (dir) => {
      process.env.ELITEA_ORIGIN = "elitea.example.com";
      const h = makePi();
      registerTools(h.pi, () => dir);
      const result = await h.call("elitea_list_agents");
      assert.match(result.content[0].text, /ELITEA_ORIGIN is not an address/);
      assert.equal(elitea.requests.length, 0);
    });
  } finally {
    await elitea.close();
  }
});
