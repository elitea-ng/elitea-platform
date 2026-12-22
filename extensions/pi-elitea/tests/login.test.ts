import assert from "node:assert/strict";
import { test } from "node:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { OAuthLoginCallbacks } from "@earendil-works/pi-ai/oauth";
import { createExtension, LOGIN_TIMEOUT_MESSAGE } from "../src/extension.ts";
import { TokenError } from "../src/core/auth.ts";
import { json, startStub, type StubHandler, type StubRequest } from "./support/stub.ts";

const ENV_KEYS = ["ELITEA_ORIGIN", "ELITEA_API_KEY"] as const;

async function withDeployment<T>(
  handler: (origin: string) => StubHandler,
  models: (origin: string) => unknown,
  run: (ctx: { dir: string; origin: string; requests: StubRequest[] }) => Promise<T>,
): Promise<T> {
  const saved = ENV_KEYS.map((k) => process.env[k]);
  for (const k of ENV_KEYS) delete process.env[k];
  const dir = await mkdtemp(join(tmpdir(), "pi-login-test-"));
  let stubOrigin = "";
  const stub = await startStub((req, res) => handler(stubOrigin)(req, res));
  stubOrigin = stub.origin;
  await writeFile(join(dir, "models.json"), JSON.stringify(models(stub.origin)));
  try {
    return await run({ dir, origin: stub.origin, requests: stub.requests });
  } finally {
    ENV_KEYS.forEach((k, i) => { if (saved[i] === undefined) delete process.env[k]; else process.env[k] = saved[i]; });
    await stub.close();
    await rm(dir, { recursive: true, force: true });
  }
}

const modelsFor = (apiKey?: string) => (origin: string) => ({
  providers: { elitea: { baseUrl: `${origin}/llm/v1`, ...(apiKey ? { apiKey } : {}) } },
});

const discoveryDoc = (origin: string) => ({
  client_contract: "1.2",
  server_version: "9.9.9",
  native_auth: {
    issuer: origin,
    authorization_endpoint: `${origin}/auth/native/authorize`,
    token_endpoint: `${origin}/auth/native/token`,
    revocation_endpoint: `${origin}/auth/native/revoke`,
    code_challenge_methods_supported: ["S256"],
  },
});

function callbacks(over: Partial<OAuthLoginCallbacks> = {}): OAuthLoginCallbacks & { urls: string[]; instructions: string[] } {
  const urls: string[] = [];
  const instructions: string[] = [];
  return {
    urls,
    instructions,
    onAuth: (info: { url: string; instructions?: string }) => { urls.push(info.url); if (info.instructions) instructions.push(info.instructions); },
    onPrompt: async () => "",
    ...over,
  } as never;
}

test("login: the browser sign-in completes through the loopback callback", async () => {
  await withDeployment(
    (origin) => (req, res) => {
      if (req.url === "/.well-known/elitea-client") return json(res, 200, discoveryDoc(origin));
      if (req.url === "/auth/native/token") return json(res, 200, { access_token: "at", refresh_token: "rt", expires_in: 900, device_id: "d1" });
      res.writeHead(404).end();
    },
    modelsFor(),
    async ({ dir, origin, requests }) => {
      const ext = createExtension({ getAgentDir: () => dir, loginTimeoutMs: 5000 });
      const cb = callbacks();
      cb.onAuth = (info: { url: string }) => {
        cb.urls.push(info.url);
        const authorize = new URL(info.url);
        assert.equal(authorize.searchParams.get("client_id"), "pi-extension");
        assert.equal(authorize.searchParams.get("code_challenge_method"), "S256");
        const redirect = authorize.searchParams.get("redirect_uri") as string;
        const state = authorize.searchParams.get("state") as string;
        void fetch(`${redirect}?code=the-code&state=${state}&iss=${encodeURIComponent(origin)}`);
      };
      const credentials = await ext.login(cb);
      assert.equal(credentials.access, "at");
      assert.equal(credentials.refresh, "rt");
      const exchange = requests.find((r) => r.url === "/auth/native/token");
      assert.ok(exchange);
      const form = new URLSearchParams(exchange.body);
      assert.equal(form.get("grant_type"), "authorization_code");
      assert.equal(form.get("code"), "the-code");
      assert.equal(form.get("client_id"), "pi-extension");
    },
  );
});

test("login: the manual paste wins when the browser cannot reach the loopback", async () => {
  await withDeployment(
    (origin) => (req, res) => {
      if (req.url === "/.well-known/elitea-client") return json(res, 200, discoveryDoc(origin));
      if (req.url === "/auth/native/token") return json(res, 200, { access_token: "at2", refresh_token: "rt2", expires_in: 900 });
      res.writeHead(404).end();
    },
    modelsFor(),
    async ({ dir, origin }) => {
      const ext = createExtension({ getAgentDir: () => dir, loginTimeoutMs: 5000 });
      let state = "";
      const cb = callbacks({
        onManualCodeInput: async () => {
          await new Promise((r) => setTimeout(r, 50));
          return `http://127.0.0.1:1/oauth/callback?code=c&state=${state}&iss=${encodeURIComponent(origin)}`;
        },
      });
      cb.onAuth = (info: { url: string }) => { state = new URL(info.url).searchParams.get("state") as string; };
      assert.equal((await ext.login(cb)).access, "at2");
    },
  );
});

test("login: an unregistered client ends at the deadline with what an admin must register (was: hung forever)", async () => {
  await withDeployment(
    (origin) => (req, res) => {
      // The /authorize page of a deployment without the client is HTML 400 and never redirects.
      if (req.url === "/.well-known/elitea-client") return json(res, 200, discoveryDoc(origin));
      res.writeHead(400, { "content-type": "text/html" }).end("This app is not registered with this server.");
    },
    modelsFor(),
    async ({ dir }) => {
      const ext = createExtension({ getAgentDir: () => dir, loginTimeoutMs: 150 });
      const cb = callbacks();
      const started = Date.now();
      await assert.rejects(() => ext.login(cb), (error: unknown) => {
        assert.ok(error instanceof Error);
        assert.equal(error.message, LOGIN_TIMEOUT_MESSAGE);
        assert.match(error.message, /pi-extension/);
        assert.match(error.message, /http:\/\/127\.0\.0\.1\/oauth\/callback/);
        assert.match(error.message, /ELITEA_API_KEY/);
        return true;
      });
      assert.ok(Date.now() - started < 3000);
      assert.match(cb.instructions.join(" "), /pi-extension/);
    },
  );
});

test("login: cancelling ends the wait", async () => {
  await withDeployment(
    (origin) => (req, res) => req.url === "/.well-known/elitea-client" ? json(res, 200, discoveryDoc(origin)) : res.writeHead(404).end(),
    modelsFor(),
    async ({ dir }) => {
      const ext = createExtension({ getAgentDir: () => dir, loginTimeoutMs: 5000 });
      const controller = new AbortController();
      const cb = callbacks({ signal: controller.signal });
      setTimeout(() => controller.abort(), 100);
      await assert.rejects(() => ext.login(cb), /cancelled/i);
    },
  );
});

test("login: a callback without onManualCodeInput does not crash the race", async () => {
  await withDeployment(
    (origin) => (req, res) => req.url === "/.well-known/elitea-client" ? json(res, 200, discoveryDoc(origin)) : res.writeHead(404).end(),
    modelsFor(),
    async ({ dir }) => {
      const ext = createExtension({ getAgentDir: () => dir, loginTimeoutMs: 100 });
      await assert.rejects(() => ext.login(callbacks()), /did not complete/);
    },
  );
});

test("login: a token endpoint that answers 426 surfaces the update text", async () => {
  await withDeployment(
    (origin) => (req, res) => {
      if (req.url === "/.well-known/elitea-client") return json(res, 200, discoveryDoc(origin));
      if (req.url === "/auth/native/token") return json(res, 426, { error: "client_upgrade_required", min_client_version: "9.0.0" });
      res.writeHead(404).end();
    },
    modelsFor(),
    async ({ dir, origin }) => {
      const ext = createExtension({ getAgentDir: () => dir, loginTimeoutMs: 5000 });
      const cb = callbacks();
      cb.onAuth = (info: { url: string }) => {
        const u = new URL(info.url);
        void fetch(`${u.searchParams.get("redirect_uri")}?code=c&state=${u.searchParams.get("state")}&iss=${encodeURIComponent(origin)}`);
      };
      await assert.rejects(() => ext.login(cb), /9\.0\.0[\s\S]*pi update|pi update[\s\S]*9\.0\.0/);
    },
  );
});

test("login: a PAT-only deployment takes the PAT from a $ENV reference, not the literal text", async () => {
  process.env.TEST_PI_PAT = "pat-from-env";
  try {
    await withDeployment(
      (_o) => (req, res) => req.url === "/.well-known/elitea-client" ? json(res, 200, { native_auth: null }) : res.writeHead(404).end(),
      modelsFor("$TEST_PI_PAT"),
      async ({ dir }) => {
        const credentials = await createExtension({ getAgentDir: () => dir }).login(callbacks());
        assert.equal(credentials.access, "pat-from-env");
      },
    );
  } finally {
    delete process.env.TEST_PI_PAT;
  }
});

test("login: a !command apiKey is not stored as the token; the user is told Pi runs it", async () => {
  await withDeployment(
    () => (req, res) => req.url === "/.well-known/elitea-client" ? json(res, 200, { native_auth: null }) : res.writeHead(404).end(),
    modelsFor("!pass show elitea"),
    async ({ dir }) => {
      await assert.rejects(() => createExtension({ getAgentDir: () => dir }).login(callbacks()), (e: unknown) => {
        assert.ok(e instanceof Error);
        assert.match(e.message, /!command/);
        assert.ok(!e.message.includes("pass show elitea"));
        return true;
      });
    },
  );
});

test("login: a configured PAT works while discovery is down", async () => {
  await withDeployment(
    () => (_req, res) => { res.writeHead(503).end(); },
    modelsFor("literal-pat"),
    async ({ dir }) => {
      const credentials = await createExtension({ getAgentDir: () => dir }).login(callbacks());
      assert.equal(credentials.access, "literal-pat");
    },
  );
});

test("refresh: a down deployment is a transient error that keeps the sign-in", async () => {
  await withDeployment(
    () => (_req, res) => { res.writeHead(503).end(); },
    modelsFor(),
    async ({ dir }) => {
      const ext = createExtension({ getAgentDir: () => dir });
      const error = await ext.refresh({ access: "a", refresh: "r", expires: 0 } as never, new AbortController().signal).then(() => null, (e: unknown) => e);
      assert.ok(error instanceof TokenError);
      assert.equal(error.kind, "transient");
    },
  );
});

test("refresh: a revoked device says to sign in again", async () => {
  await withDeployment(
    (origin) => (req, res) => {
      if (req.url === "/.well-known/elitea-client") return json(res, 200, discoveryDoc(origin));
      json(res, 401, { error: "device_revoked" }, { "www-authenticate": 'Bearer error="invalid_token", error_description="device_revoked"' });
    },
    modelsFor(),
    async ({ dir }) => {
      const ext = createExtension({ getAgentDir: () => dir });
      await assert.rejects(
        () => ext.refresh({ access: "a", refresh: "r", expires: 0 } as never, new AbortController().signal),
        /\/login elitea/,
      );
    },
  );
});

test("login: the deadline stops once the callback arrives, so a slow code exchange is not cut off", async () => {
  await withDeployment(
    (origin) => async (req, res) => {
      if (req.url === "/.well-known/elitea-client") return json(res, 200, discoveryDoc(origin));
      if (req.url === "/auth/native/token") {
        await new Promise((r) => setTimeout(r, 400)); // longer than the 150 ms deadline
        return json(res, 200, { access_token: "slow", refresh_token: "rt", expires_in: 900 });
      }
      res.writeHead(404).end();
    },
    modelsFor(),
    async ({ dir, origin }) => {
      const ext = createExtension({ getAgentDir: () => dir, loginTimeoutMs: 150 });
      const cb = callbacks();
      cb.onAuth = (info: { url: string }) => {
        const u = new URL(info.url);
        void fetch(`${u.searchParams.get("redirect_uri")}?code=c&state=${u.searchParams.get("state")}&iss=${encodeURIComponent(origin)}`);
      };
      assert.equal((await ext.login(cb)).access, "slow");
    },
  );
});
