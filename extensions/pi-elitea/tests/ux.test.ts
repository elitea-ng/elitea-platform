import assert from "node:assert/strict";
import { test } from "node:test";
import { mkdtemp, readFile, rm, stat, writeFile, chmod } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { registerAccount, formatDevices } from "../src/account.ts";
import { registerGreeting, ONBOARDING } from "../src/greeting.ts";
import { ApiError } from "../src/core/api.ts";
import { compareVersions, versionProblem } from "../src/core/discovery.ts";
import { createExtension, CLIENT_VERSION } from "../src/extension.ts";
import { ProjectResolver } from "../src/core/projects.ts";
import { registerTools } from "../src/tools.ts";
import { refreshToken } from "../src/core/auth.ts";
import { json, startStub } from "./support/stub.ts";
import { PROJECT, THIRD_PROJECT, PROJECT_LIST, USER } from "./support/ids.ts";

type Cmd = { handler: (args: string, ctx: unknown) => Promise<void> };
function makePi() {
  const commands = new Map<string, Cmd>();
  const handlers = new Map<string, (event: unknown, ctx: unknown) => unknown>();
  const pi = {
    registerCommand(name: string, def: Cmd) { commands.set(name, def); },
    on(event: string, h: (event: unknown, ctx: unknown) => unknown) { handlers.set(event, h); return () => {}; },
    registerTool() {},
    registerFlag() {},
    getFlag() { return undefined; },
    registerMcpServer() {},
  } as never;
  const notes: string[] = [];
  const status: Array<string | undefined> = [];
  const ctx = {
    modelRegistry: { getApiKeyForProvider: async () => "tok-ux" },
    ui: {
      notify: (t: string) => { notes.push(t); },
      confirm: async () => true,
      setStatus: (_k: string, t: string | undefined) => { status.push(t); },
    },
    signal: new AbortController().signal,
    cwd: "/tmp",
    isProjectTrusted: () => true,
  };
  return { pi, commands, handlers, notes, status, ctx };
}

async function agentDir(models: unknown, auth?: unknown) {
  const dir = await mkdtemp(join(tmpdir(), "pi-ux-test-"));
  await writeFile(join(dir, "models.json"), JSON.stringify(models));
  if (auth) await writeFile(join(dir, "auth.json"), JSON.stringify(auth));
  return dir;
}

/** Poll a condition against a deadline (no fixed sleeps). */
async function until(condition: () => boolean, deadlineMs = 5_000): Promise<void> {
  const end = Date.now() + deadlineMs;
  while (!condition()) {
    if (Date.now() > end) throw new Error("condition not met before the deadline");
    await new Promise((r) => setImmediate(r));
  }
}

const clean = () => { delete process.env.ELITEA_ORIGIN; delete process.env.ELITEA_API_KEY; };

test("logout: revokes the stored refresh token at the revocation endpoint (RFC 7009, no bearer)", async () => {
  clean();
  let origin = "";
  const stub = await startStub((req, res) => {
    if (req.url === "/.well-known/elitea-client") {
      return json(res, 200, { native_auth: {
        issuer: origin, authorization_endpoint: `${origin}/a`, token_endpoint: `${origin}/t`,
        revocation_endpoint: `${origin}/auth/native/revoke`, code_challenge_methods_supported: ["S256"],
      } });
    }
    if (req.url === "/auth/native/revoke") return res.writeHead(200).end();
    res.writeHead(404).end();
  });
  origin = stub.origin;
  const dir = await agentDir(
    { providers: { elitea: { baseUrl: `${origin}/llm/v1` } } },
    { elitea: { type: "oauth", access: "acc", refresh: "ref-token", expires: Date.now() + 1000 } },
  );
  try {
    const h = makePi();
    registerAccount(h.pi, () => dir);
    await h.commands.get("elitea-logout")!.handler("", h.ctx);
    const revoke = stub.requests.find((r) => r.url === "/auth/native/revoke");
    assert.ok(revoke);
    const form = new URLSearchParams(revoke.body);
    assert.equal(form.get("token"), "ref-token");
    assert.equal(form.get("token_type_hint"), "refresh_token");
    assert.equal(form.get("client_id"), "pi-extension");
    assert.equal(revoke.headers.authorization, undefined);
    assert.match(h.notes.at(-1) ?? "", /revoked/);
    assert.ok(!(h.notes.at(-1) ?? "").includes("ref-token"));
  } finally {
    await stub.close();
    await rm(dir, { recursive: true, force: true });
  }
});

test("logout: a failed revoke is reported, not claimed", async () => {
  clean();
  let origin = "";
  const stub = await startStub((req, res) => {
    if (req.url === "/.well-known/elitea-client") {
      return json(res, 200, { native_auth: {
        issuer: origin, authorization_endpoint: `${origin}/a`, token_endpoint: `${origin}/t`,
        revocation_endpoint: `${origin}/auth/native/revoke`, code_challenge_methods_supported: ["S256"],
      } });
    }
    res.writeHead(503).end();
  });
  origin = stub.origin;
  const dir = await agentDir(
    { providers: { elitea: { baseUrl: `${origin}/llm/v1` } } },
    { elitea: { type: "oauth", access: "a", refresh: "r", expires: 0 } },
  );
  try {
    const h = makePi();
    registerAccount(h.pi, () => dir);
    await h.commands.get("elitea-logout")!.handler("", h.ctx);
    assert.match(h.notes.at(-1) ?? "", /did not confirm/);
  } finally {
    await stub.close();
    await rm(dir, { recursive: true, force: true });
  }
});

test("logout: with no stored browser sign-in nothing is sent", async () => {
  clean();
  const stub = await startStub((_r, res) => res.writeHead(404).end());
  const dir = await agentDir({ providers: { elitea: { baseUrl: `${stub.origin}/llm/v1` } } });
  try {
    const h = makePi();
    registerAccount(h.pi, () => dir);
    await h.commands.get("elitea-logout")!.handler("", h.ctx);
    assert.equal(stub.requests.length, 0);
    assert.match(h.notes.at(-1) ?? "", /No Elitea browser sign-in is stored/);
  } finally {
    await stub.close();
    await rm(dir, { recursive: true, force: true });
  }
});

test("devices: lists the account's devices and revokes one by id after confirmation", async () => {
  clean();
  const stub = await startStub((req, res) => {
    if (req.method === "GET" && req.url === "/api/v2/auth/native/devices") {
      return json(res, 200, { devices: [
        { id: "d1", client_id: "pi-extension", device_name: "Pi on Linux", platform: "linux", client_version: "0.2.0", last_seen_at: "2026-12-21T10:00:00Z", current: true },
        { id: "d2", client_id: "desktop", device_name: "Laptop", platform: "macos", client_version: "1.0.0", last_seen_at: "2026-12-01T10:00:00Z", current: false },
      ] });
    }
    if (req.method === "DELETE" && req.url === "/api/v2/auth/native/devices/d2") return res.writeHead(204).end();
    res.writeHead(404).end();
  });
  const dir = await agentDir({ providers: { elitea: { baseUrl: `${stub.origin}/llm/v1` } } });
  try {
    const h = makePi();
    registerAccount(h.pi, () => dir);
    await h.commands.get("elitea-devices")!.handler("", h.ctx);
    assert.match(h.notes.at(-1) ?? "", /d1 .*Pi on Linux.*\(this device\)/);
    assert.match(h.notes.at(-1) ?? "", /d2 .*Laptop/);
    await h.commands.get("elitea-devices")!.handler("revoke d2", h.ctx);
    assert.match(h.notes.at(-1) ?? "", /Device d2 revoked/);
    assert.equal(stub.requests.at(-1)?.method, "DELETE");
    assert.equal(stub.requests.at(-1)?.headers.authorization, "Bearer tok-ux");
  } finally {
    await stub.close();
    await rm(dir, { recursive: true, force: true });
  }
});

test("devices: formatDevices handles the empty list", () => {
  assert.equal(formatDevices([]), "No signed-in devices.");
});

test("greeting: silent without a configured deployment; first run shows onboarding; later runs are silent until the version changes", async () => {
  clean();
  const unconfigured = await mkdtemp(join(tmpdir(), "pi-ux-test-"));
  const dir = await agentDir({ providers: { elitea: { baseUrl: "https://e.example.com/llm/v1" } } });
  try {
    const a = makePi();
    registerGreeting(a.pi, () => unconfigured);
    await a.handlers.get("session_start")!({}, a.ctx);
    assert.equal(a.notes.length, 0);

    const b = makePi();
    registerGreeting(b.pi, () => dir);
    await b.handlers.get("session_start")!({}, b.ctx);
    assert.equal(b.notes.length, 1);
    assert.ok(b.notes[0].startsWith(ONBOARDING));
    await b.handlers.get("session_start")!({}, b.ctx);
    assert.equal(b.notes.length, 1, "second session is silent");

    await writeFile(join(dir, "extensions", "pi-elitea", "greeting.json"), JSON.stringify({ lastSeenVersion: "0.0.1" }));
    await b.handlers.get("session_start")!({}, b.ctx);
    assert.equal(b.notes.length, 2);
    assert.ok(!b.notes[1].includes("three steps"), "an update shows what's new, not onboarding");
    assert.equal(JSON.parse(await readFile(join(dir, "extensions", "pi-elitea", "greeting.json"), "utf8")).lastSeenVersion, CLIENT_VERSION);
  } finally {
    await rm(unconfigured, { recursive: true, force: true });
    await rm(dir, { recursive: true, force: true });
  }
});

test("versions: comparison and the pre-check message", () => {
  assert.ok(compareVersions("0.1.9", "0.2.0") < 0);
  assert.equal(compareVersions("1.0", "1.0.0"), 0);
  assert.ok(compareVersions("1.2.0-beta", "1.1.9") > 0);
  const discovery = { nativeAuth: null, minClientVersion: { "pi-extension": "0.3.0" } };
  assert.match(versionProblem(discovery, "pi-extension", "0.2.0") ?? "", /needs 0\.3\.0 or newer/);
  assert.equal(versionProblem(discovery, "pi-extension", "0.3.0"), null);
  assert.equal(versionProblem(discovery, "other", "0.0.1"), null);
  assert.equal(versionProblem({ nativeAuth: null }, "pi-extension", "0.0.1"), null);
});

test("login: a deployment whose minimum is above this version says to update before opening a browser", async () => {
  clean();
  let origin = "";
  const stub = await startStub((req, res) => {
    if (req.url === "/.well-known/elitea-client") {
      return json(res, 200, {
        min_client_version: { "pi-extension": "99.0.0" },
        native_auth: { issuer: origin, authorization_endpoint: `${origin}/a`, token_endpoint: `${origin}/t`, revocation_endpoint: `${origin}/r`, code_challenge_methods_supported: ["S256"] },
      });
    }
    res.writeHead(404).end();
  });
  origin = stub.origin;
  const dir = await agentDir({ providers: { elitea: { baseUrl: `${origin}/llm/v1` } } });
  try {
    let opened = false;
    const ext = createExtension({ getAgentDir: () => dir, loginTimeoutMs: 1000 });
    await assert.rejects(
      () => ext.login({ onAuth: () => { opened = true; }, onPrompt: async () => "" } as never),
      /needs 99\.0\.0 or newer/,
    );
    assert.equal(opened, false);
  } finally {
    await stub.close();
    await rm(dir, { recursive: true, force: true });
  }
});

test("login: a pasted bare code is refused with the instruction to paste the full URL", async () => {
  clean();
  let origin = "";
  const stub = await startStub((req, res) => {
    if (req.url === "/.well-known/elitea-client") {
      return json(res, 200, { native_auth: { issuer: origin, authorization_endpoint: `${origin}/a`, token_endpoint: `${origin}/t`, revocation_endpoint: `${origin}/r`, code_challenge_methods_supported: ["S256"] } });
    }
    res.writeHead(404).end();
  });
  origin = stub.origin;
  const dir = await agentDir({ providers: { elitea: { baseUrl: `${origin}/llm/v1` } } });
  try {
    const ext = createExtension({ getAgentDir: () => dir, loginTimeoutMs: 2000 });
    await assert.rejects(
      () => ext.login({ onAuth: () => {}, onPrompt: async () => "", onManualCodeInput: async () => "just-a-code" } as never),
      /full redirect URL/,
    );
    assert.equal(stub.requests.filter((r) => r.url === "/t").length, 0, "no token request for a bad paste");
  } finally {
    await stub.close();
    await rm(dir, { recursive: true, force: true });
  }
});

test("refresh: the form carries client_version so the device's recorded version stays current", async () => {
  const stub = await startStub((_r, res) => json(res, 200, { access_token: "a", refresh_token: "r2", expires_in: 900 }));
  try {
    await refreshToken(`${stub.origin}/token`, "r1");
    assert.equal(new URLSearchParams(stub.requests[0].body).get("client_version"), CLIENT_VERSION);
  } finally {
    await stub.close();
  }
});

function resolverClient(counts: Record<string, number>, authorStatus = 200) {
  return {
    async get<T>(path: string): Promise<T> {
      counts[path] = (counts[path] ?? 0) + 1;
      if (path === "/social/author") {
        if (authorStatus !== 200) throw new ApiError("unauthenticated", "401", 401);
        return { id: USER, personal_project_id: PROJECT } as T;
      }
      return [{ id: PROJECT, name: "Personal", suspended: false }] as T;
    },
  } as never;
}

test("projects: one /social/author call per resolution, and a fresh answer costs no request (was: 3-4 calls per tool call)", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-ux-test-"));
  try {
    const counts: Record<string, number> = {};
    let now = 1_000;
    const resolver = new ProjectResolver(() => resolverClient(counts), dir, "https://e.example.com", { now: () => now, ttlMs: 30_000 });
    await resolver.current();
    assert.equal(counts["/social/author"], 1);
    assert.equal(counts[PROJECT_LIST], 1);
    await resolver.current();
    await resolver.current();
    assert.equal(counts["/social/author"], 1, "cached within the TTL");
    now += 31_000;
    await resolver.current();
    assert.equal(counts[PROJECT_LIST], 2, "re-read after the TTL");
    assert.equal(counts["/social/author"], 2);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("projects: a 401 propagates instead of reading as 'no usable project' (was: swallowed to null)", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-ux-test-"));
  try {
    const resolver = new ProjectResolver(() => resolverClient({}, 401), dir, "https://e.example.com");
    await assert.rejects(() => resolver.resolve(), (e: unknown) => e instanceof ApiError && e.kind === "unauthenticated");
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("projects: switching clears the cache so the new project applies at once", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-ux-test-"));
  try {
    const client = {
      async get<T>(path: string): Promise<T> {
        if (path === "/social/author") return { id: USER, personal_project_id: PROJECT } as T;
        return [{ id: PROJECT, name: "Personal", suspended: false }, { id: THIRD_PROJECT, name: "Work", suspended: false }] as T;
      },
    } as never;
    const resolver = new ProjectResolver(() => client, dir, "https://e.example.com", { ttlMs: 60_000 });
    assert.equal((await resolver.current()).project?.id, PROJECT);
    await resolver.switch(THIRD_PROJECT);
    assert.equal((await resolver.current()).project?.id, THIRD_PROJECT);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("footer: the session shows the resolved project in the status line", async () => {
  clean();
  const stub = await startStub((req, res) => {
    const url = req.url.split("?")[0];
    if (url.endsWith("/social/author")) return json(res, 200, { id: USER, personal_project_id: PROJECT });
    if (url.endsWith(PROJECT_LIST)) return json(res, 200, [{ id: PROJECT, name: "Personal", suspended: false }]);
    res.writeHead(404).end();
  });
  const dir = await agentDir({ providers: { elitea: { baseUrl: `${stub.origin}/llm/v1` } } });
  try {
    const h = makePi();
    registerTools(h.pi, () => dir);
    await h.handlers.get("session_start")!({}, h.ctx);
    await until(() => h.status.length > 0);
    assert.deepEqual(h.status, ["Elitea: Personal"]);
  } finally {
    await stub.close();
    await rm(dir, { recursive: true, force: true });
  }
});

test("projects: an answer with no project is not cached, so a just-provisioned personal project shows at once", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-ux-test-"));
  try {
    let provisioned = false;
    const client = {
      async get<T>(path: string): Promise<T> {
        if (path === "/social/author") return { id: USER, personal_project_id: provisioned ? PROJECT : "" } as T;
        return (provisioned ? [{ id: PROJECT, name: "Personal", suspended: false }] : []) as T;
      },
    } as never;
    const resolver = new ProjectResolver(() => client, dir, "https://e.example.com", { ttlMs: 60_000, retryDelayMs: 1 });
    assert.equal((await resolver.current()).project, null);
    provisioned = true;
    assert.equal((await resolver.current()).project?.id, PROJECT);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("projects: a resolution that began before a switch does not put the old project back", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-ux-test-"));
  try {
    let release!: () => void;
    const gate = new Promise<void>((r) => { release = r; });
    let first = true;
    const client = {
      async get<T>(path: string): Promise<T> {
        if (path === "/social/author") {
          if (first) { first = false; await gate; }
          return { id: USER, personal_project_id: PROJECT } as T;
        }
        return [{ id: PROJECT, name: "Personal", suspended: false }, { id: THIRD_PROJECT, name: "Work", suspended: false }] as T;
      },
    } as never;
    const resolver = new ProjectResolver(() => client, dir, "https://e.example.com", { ttlMs: 60_000 });
    const inFlight = resolver.current(); // blocked on the profile read
    await resolver.switch(THIRD_PROJECT);
    release();
    await inFlight;
    assert.equal((await resolver.current()).project?.id, THIRD_PROJECT);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("projects: a failed profile read is not cached", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-ux-test-"));
  try {
    let authorUp = false;
    const counts = { author: 0 };
    const client = {
      async get<T>(path: string): Promise<T> {
        if (path === "/social/author") {
          counts.author++;
          if (!authorUp) throw new ApiError("server", "503", 503);
          return { id: USER, personal_project_id: PROJECT } as T;
        }
        return [{ id: PROJECT, name: "Personal", suspended: false }] as T;
      },
    } as never;
    const resolver = new ProjectResolver(() => client, dir, "https://e.example.com", { ttlMs: 60_000 });
    await resolver.resolve(); // caches `cached`, profile failed so nothing fresh
    await resolver.current();
    const before = counts.author;
    authorUp = true;
    const again = await resolver.current();
    assert.ok(counts.author > before, "re-read after the failed profile read");
    assert.equal(again.personalProjectId, PROJECT);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("state files: an existing file is tightened to 0600 and the directory is 0700", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-ux-test-"));
  try {
    const stateDir = join(dir, "state");
    const resolver = new ProjectResolver(() => resolverClient({}), stateDir, "https://e.example.com");
    await resolver.switch(PROJECT);
    await chmod(join(stateDir, "projects.json"), 0o644);
    resolver.resetCache();
    await resolver.switch(PROJECT);
    assert.equal((await stat(join(stateDir, "projects.json"))).mode & 0o777, 0o600);
    assert.equal((await stat(stateDir)).mode & 0o777, 0o700);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("devices: a revoked row is not listed as signed in", () => {
  const text = formatDevices([
    { id: "a", device_name: "Live" },
    { id: "b", device_name: "Gone", revoked_at: "2026-12-01T00:00:00Z" },
  ]);
  assert.match(text, /Live/);
  assert.ok(!text.includes("Gone"));
  assert.equal(formatDevices([{ id: "b", revoked_at: "2026-12-01T00:00:00Z" }]), "No signed-in devices.");
});

test("devices: revoking the current device asks a stronger question; no confirm means no revoke", async () => {
  clean();
  const stub = await startStub((req, res) => {
    if (req.method === "GET") return json(res, 200, { devices: [{ id: "me", current: true, device_name: "Pi" }] });
    res.writeHead(204).end();
  });
  const dir = await agentDir({ providers: { elitea: { baseUrl: `${stub.origin}/llm/v1` } } });
  try {
    const h = makePi();
    const asked: string[] = [];
    (h.ctx.ui as { confirm: unknown }).confirm = async (title: string) => { asked.push(title); return false; };
    registerAccount(h.pi, () => dir);
    await h.commands.get("elitea-devices")!.handler("revoke me", h.ctx);
    assert.deepEqual(asked, ["Revoke THIS device"]);
    assert.equal(stub.requests.filter((r) => r.method === "DELETE").length, 0);

    const noUi = makePi();
    (noUi.ctx as { hasUI?: boolean }).hasUI = false;
    registerAccount(noUi.pi, () => dir);
    await noUi.commands.get("elitea-devices")!.handler("revoke me", noUi.ctx);
    assert.match(noUi.notes.at(-1) ?? "", /interactive confirmation/);
    assert.equal(stub.requests.filter((r) => r.method === "DELETE").length, 0);
  } finally {
    await stub.close();
    await rm(dir, { recursive: true, force: true });
  }
});

test("footer: a transient failure leaves the footer alone; a 401 says signed out", async () => {
  clean();
  let mode: "ok" | "503" | "401" = "ok";
  const stub = await startStub((req, res) => {
    const url = req.url.split("?")[0];
    if (mode === "503") return res.writeHead(503).end();
    if (mode === "401") return json(res, 401, { error: "x" });
    if (url.endsWith("/social/author")) return json(res, 200, { id: USER, personal_project_id: PROJECT });
    if (url.endsWith(PROJECT_LIST)) return json(res, 200, [{ id: PROJECT, name: "Personal", suspended: false }]);
    res.writeHead(404).end();
  });
  const dir = await agentDir({ providers: { elitea: { baseUrl: `${stub.origin}/llm/v1` } } });
  try {
    const h = makePi();
    registerTools(h.pi, () => dir);
    await h.handlers.get("session_start")!({}, h.ctx);
    await until(() => h.status.length === 1);
    mode = "503";
    await h.handlers.get("session_start")!({}, h.ctx);
    await until(() => stub.requests.length > 2);
    mode = "401";
    await h.handlers.get("session_start")!({}, h.ctx);
    await until(() => h.status.some((t) => /signed out/.test(t ?? "")));
    assert.ok(!h.status.includes(undefined), "the footer was never blanked");
  } finally {
    await stub.close();
    await rm(dir, { recursive: true, force: true });
  }
});
