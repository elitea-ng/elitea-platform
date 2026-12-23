import assert from "node:assert/strict";
import { stat } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { CLIENT, browserFollows } from "./support/deployment.ts";
import { run } from "./support/harness.ts";
import { inWorld } from "./support/world.ts";

const posix = process.platform !== "win32";

test("login: the browser flow signs in with PKCE and a loopback redirect, and stores the session owner-only", async () => {
  await inWorld({}, async (w) => {
    let opened = "";
    const result = await run(w.setup({ openBrowser: async (url) => { opened = url; void browserFollows(w.deployment, url); return true; } }), "login");
    assert.equal(result.code, 0, result.err);
    assert.equal(result.out, "", "nothing on standard output for a person to take for a result");
    assert.match(result.err, /Signed in to http:\/\/127\.0\.0\.1:\d+ as Example User/);
    // What the server saw: the registered client, a loopback redirect with a port, S256, a device name and platform.
    const [seen] = w.deployment.authorizations;
    assert.equal(seen.client_id, CLIENT);
    assert.match(seen.redirect_uri, /^http:\/\/127\.0\.0\.1:\d+\/oauth\/callback$/);
    assert.equal(seen.code_challenge_method, "S256");
    assert.match(seen.device_name, /^elitea-cli/);
    assert.equal(opened.startsWith(`${w.deployment.origin}/api/v2/auth/native/authorize?`), true);
    const stored = await w.session();
    assert.equal(stored.origin, w.deployment.origin);
    assert.match(stored.credentials.access, /^elnat_/);
    if (posix) {
      assert.equal((await stat(join(w.dir, "session.json"))).mode & 0o777, 0o600);
      assert.equal((await stat(w.dir)).mode & 0o777, 0o700);
    }
    // The tokens are in the file and nowhere in what the person saw.
    assert.ok(!result.err.includes(stored.credentials.access) && !result.err.includes(stored.credentials.refresh));
  });
});

test("login --json: one JSON document on standard output", async () => {
  await inWorld({}, async (w) => {
    const result = await run(w.setup({ openBrowser: async (url) => { void browserFollows(w.deployment, url); return true; } }), "login", "--json");
    assert.equal(result.code, 0);
    const body = JSON.parse(result.out);
    assert.equal(body.signed_in, true);
    assert.equal(body.origin, w.deployment.origin);
    assert.equal(body.user.name, "Example User");
    assert.ok(!result.out.includes("elnat_") && !result.out.includes("elnrt_"));
  });
});

/** The sign-in address that a command printed on standard error. */
const printedAddress = (printed: string) => /(http:\/\/127\.0\.0\.1:\d+\/api\/v2\/auth\/native\/authorize\?\S+)/.exec(printed)?.[1];

/** A person who opens the printed address on another machine and pastes the address their browser ended on. */
const pastes = (w: { deployment: Parameters<typeof browserFollows>[0] }, edit: (location: string) => string = (x) => x) =>
  async (printed: () => string): Promise<string | null> => {
    for (let waited = 0; waited < 5_000; waited += 20) {
      const url = printedAddress(printed());
      if (url) {
        const result = await w.deployment.authorize(url);
        return "location" in result ? edit(result.location) : null;
      }
      await new Promise((resolve) => setTimeout(resolve, 20));
    }
    return null;
  };

test("login --no-browser: nothing is opened, and the pasted redirect address finishes the sign-in", async () => {
  await inWorld({}, async (w) => {
    let opened = false;
    const result = await run(w.setup({ openBrowser: async () => { opened = true; return true; }, typed: pastes(w) }), "login", "--no-browser");
    assert.equal(result.code, 0, result.err);
    assert.equal(opened, false);
    assert.match(result.err, /paste it here/);
    assert.match((await w.session()).credentials.access, /^elnat_/);
  });
});

test("login --no-browser: a pasted address from another sign-in, another deployment or without state is refused, and nothing is stored", async () => {
  for (const [what, edit, message] of [
    ["state", (l: string) => l.replace(/state=[^&]+/, "state=other"), /another sign-in/],
    ["issuer", (l: string) => l.replace(/iss=[^&]+/, "iss=https%3A%2F%2Felse.example.test"), /another deployment/],
    ["missing state and issuer", (l: string) => l.replace(/&state=[^&]+/, "").replace(/&iss=[^&]+/, ""), /no state or issuer/],
    ["an authorization error", (l: string) => `${l.split("?")[0]}?error=access_denied&error_description=No`, /authorization failed: No/],
    ["a bare code", () => "abc123", /whole address/],
  ] as const) {
    await inWorld({}, async (w) => {
      const result = await run(w.setup({ typed: pastes(w, edit) }), "login", "--no-browser");
      assert.equal(result.code, 1, `${what}: ${result.err}`);
      assert.match(result.err, message, what);
      await assert.rejects(w.session(), `${what}: nothing is stored`);
    });
  }
});

test("login --no-browser: a mistyped paste is said and asked again, and the next good paste finishes the sign-in", async () => {
  await inWorld({}, async (w) => {
    const bare = async () => "abc123";
    const result = await run(w.setup({ typed: [bare, pastes(w)] }), "login", "--no-browser");
    assert.equal(result.code, 0, result.err);
    assert.match(result.err, /whole address/);
    assert.match(result.err, /Paste the address again/);
    assert.match((await w.session()).credentials.access, /^elnat_/);
  });
});

test("login and logout: a sign-in endpoint at another address is refused, and nothing is sent there", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    w.deployment.foreignEndpoints = true;
    const login = await run(w.setup({ typed: [] }), "login", "--no-browser");
    assert.equal(login.code, 4);
    assert.match(login.err, /another address \(https:\/\/elsewhere\.example\.test\)/);
    assert.ok(!login.err.includes("code_challenge"), "no authorize address was printed");
    const logout = await run(w.setup(), "logout");
    assert.equal(logout.code, 4);
    assert.deepEqual(w.deployment.revoked, [], "no refresh token was sent anywhere");
    assert.ok(await w.session(), "the sign-in is kept");
  });
});

test("login: a deployment with no native client explains what an administrator must register", async () => {
  await inWorld({ nativeAuth: false }, async (w) => {
    const result = await run(w.setup(), "login");
    assert.equal(result.code, 4);
    assert.match(result.err, /no native client is registered/);
    assert.match(result.err, /elitea-cli/);
    assert.equal(result.out, "");
  });
});

test("login: a browser that is never finished ends with the registration an administrator must make", async () => {
  await inWorld({}, async (w) => {
    const result = await run(w.setup({ loginTimeoutMs: 150 }), "login");
    assert.equal(result.code, 1);
    assert.match(result.err, /not completed/);
    assert.match(result.err, /register the native client `elitea-cli`/);
  });
});

test("login: the sign-in ends at once when the person stops it (Ctrl-C)", async () => {
  await inWorld({}, async (w) => {
    const stop = new AbortController();
    const pending = run(w.setup({ signal: stop.signal }), "login");
    setTimeout(() => stop.abort(), 100);
    const result = await pending;
    assert.equal(result.code, 130);
    await assert.rejects(w.session());
  });
});

test("login: without an address it asks for one, and an address with a path or plain http is refused", async () => {
  await inWorld({}, async (w) => {
    const bare = { ...w.env };
    delete (bare as Record<string, string | undefined>).ELITEA_URL;
    assert.equal((await run({ env: bare }, "login")).code, 2);
    for (const url of ["https://elitea.example.test/some/path", "http://elitea.example.test", "ftp://x.example.test", "not a url", "https://u:p@elitea.example.test"]) {
      const result = await run({ env: bare }, "login", "--url", url);
      assert.equal(result.code, 2, url);
      assert.ok(!result.err.includes("p@"), "a password in an address is not echoed");
    }
  });
});

test("login: a deployment that is not reachable is a temporary problem (exit 5), one that is not Elitea is not", async () => {
  await inWorld({}, async (w) => {
    const closed = await run({ env: { ...w.env, ELITEA_URL: "http://127.0.0.1:1" } }, "login");
    assert.equal(closed.code, 5);
    w.deployment.intercept = async (_req, res) => { res.writeHead(404).end(); return true; };
    const elsewhere = await run(w.setup(), "login");
    assert.equal(elsewhere.code, 4);
  });
});
