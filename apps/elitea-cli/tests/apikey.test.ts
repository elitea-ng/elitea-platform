import assert from "node:assert/strict";
import { readdir } from "node:fs/promises";
import { test } from "node:test";
import { json } from "./support/stub.ts";
import { startStub } from "./support/stub.ts";
import { run } from "./support/harness.ts";
import { AGENT, OTHER_PROJECT, PROJECT } from "./support/ids.ts";
import { chunk, finished } from "../../../extensions/pi-elitea/tests/support/elitea.ts";
import { inWorld, type World } from "./support/world.ts";

const KEY = "elitea_pat_0f9a8b7c_5e4d3c2b1a09f8e7d6c5b4a39281706f";

/** A world whose deployment accepts KEY, and an environment that holds it and no session. */
async function keyed(w: World): Promise<Record<string, string>> {
  w.deployment.apiKeys.add(KEY);
  return { ...w.env, ELITEA_API_KEY: KEY };
}

const everything = (r: { out: string; err: string }) => `${r.out}\n${r.err}`;

test("key: ELITEA_API_KEY and ELITEA_URL sign a command in, and the deployment sees the key as a bearer", async () => {
  await inWorld({}, async (w) => {
    const env = await keyed(w);
    const result = await run({ env }, "whoami");
    assert.equal(result.code, 0, result.err);
    assert.match(result.out, /Example User/);
    assert.ok(w.deployment.bearers.length > 0);
    for (const bearer of w.deployment.bearers) assert.equal(bearer, KEY);
    assert.equal(w.deployment.requests.filter((r) => r.url.startsWith("/api/v2/auth/native")).length, 0, "no sign-in or refresh call");
  });
});

test("key: no session file is written, and the key is in no output, text or --json", async () => {
  await inWorld({}, async (w) => {
    const env = await keyed(w);
    for (const args of [["whoami"], ["whoami", "--json"]]) {
      const result = await run({ env }, ...args);
      assert.equal(result.code, 0, result.err);
      assert.ok(!everything(result).includes(KEY));
      assert.ok(!everything(result).includes("elitea_pat_"));
    }
    assert.deepEqual(await readdir(w.dir), [], "the configuration directory stays empty");
  });
});

test("key: a stored session is neither read nor changed while the key is used", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    const before = await w.session();
    const env = await keyed(w);
    const result = await run({ env }, "whoami");
    assert.equal(result.code, 0, result.err);
    assert.deepEqual(await w.session(), before);
  });
});

test("key: there is no flag for the key, and the refusal does not repeat it", async () => {
  await inWorld({}, async (w) => {
    for (const args of [["whoami", "--api-key", KEY], ["whoami", `--api-key=${KEY}`], ["whoami", "--key", KEY], ["whoami", "--token", KEY]]) {
      const result = await run({ env: w.env }, ...args);
      assert.equal(result.code, 2, args.join(" "));
      assert.ok(!everything(result).includes(KEY));
      assert.ok(!everything(result).includes("elitea_pat_"));
    }
    assert.equal(w.deployment.requests.length, 0, "nothing was sent");
  });
});

test("key: a key the deployment rejects is exit 3, in text and in --json, and the message does not say to log in", async () => {
  await inWorld({}, async (w) => {
    const env = { ...w.env, ELITEA_API_KEY: "elitea_pat_deadbeef_00000000000000000000000000000000" };
    const text = await run({ env }, "whoami");
    assert.equal(text.code, 3);
    assert.match(text.err, /did not accept the key in ELITEA_API_KEY/);
    assert.ok(!text.err.includes("Run: elitea login"));
    assert.equal(text.out, "");
    const asJson = await run({ env }, "whoami", "--json");
    assert.equal(asJson.code, 3);
    assert.equal(JSON.parse(asJson.out).error.kind, "signed_out");
    for (const r of [text, asJson]) assert.ok(!everything(r).includes("elitea_pat_deadbeef"));
    assert.deepEqual(await readdir(w.dir), [], "a rejected key leaves no file");
  });
});

test("key: without ELITEA_URL the key is not sent anywhere, even when a session names a deployment", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    const before = w.deployment.requests.length;
    const env = { ELITEA_CONFIG_DIR: w.dir, ELITEA_API_KEY: KEY, PATH: w.env.PATH };
    const result = await run({ env }, "whoami");
    assert.equal(result.code, 2);
    assert.match(result.err, /needs the deployment it is for/);
    assert.equal(w.deployment.requests.length, before);
  });
});

test("key: plain http is refused except on this machine, before anything is sent", async () => {
  await inWorld({}, async (w) => {
    const result = await run({ env: { ELITEA_CONFIG_DIR: w.dir, ELITEA_URL: "http://deployment.example.test", ELITEA_API_KEY: KEY, PATH: w.env.PATH } }, "whoami");
    assert.equal(result.code, 2);
    assert.match(result.err, /plain http/);
    assert.ok(!everything(result).includes(KEY));
    // This machine is allowed: the fake deployment itself is on loopback and answered above.
    assert.equal(w.deployment.requests.length, 0);
  });
});

test("key: a malformed key is a usage error that does not repeat it", async () => {
  await inWorld({}, async (w) => {
    const bad = "elitea_pat_has a space in it";
    const result = await run({ env: { ...w.env, ELITEA_API_KEY: bad } }, "whoami");
    assert.equal(result.code, 2);
    assert.ok(!everything(result).includes("has a space"));
    assert.equal(w.deployment.requests.length, 0);
  });
});

test("key: a redirect is not followed, so the key goes to no other host", async () => {
  const elsewhere = await startStub((_req, res) => json(res, 200, {}));
  try {
    await inWorld({}, async (w) => {
      const env = await keyed(w);
      w.deployment.redirectApiTo = elsewhere.origin;
      const result = await run({ env }, "whoami");
      assert.notEqual(result.code, 0);
      assert.equal(elsewhere.requests.length, 0, "the other host was not asked");
      assert.ok(!everything(result).includes(KEY));
    });
  } finally {
    await elsewhere.close();
  }
});

test("key: a token in a server's answer is hidden in every output, error text and --json alike", async () => {
  await inWorld({}, async (w) => {
    const env = await keyed(w);
    const echoed = "elitea_pat_aaaabbbb_ccccddddeeeeffff00001111";
    const inner = w.deployment.intercept;
    w.deployment.intercept = async (req, res) => {
      if (req.url === "/api/v2/social/author") {
        json(res, 409, { error: "conflict", message: `the token ${echoed} and ${KEY} cannot do this` });
        return true;
      }
      return (await inner?.(req, res)) ?? false;
    };
    for (const args of [["whoami"], ["whoami", "--json"]]) {
      const result = await run({ env }, ...args);
      assert.notEqual(result.code, 0);
      assert.ok(!everything(result).includes("aaaabbbb"), everything(result));
      assert.ok(!everything(result).includes(KEY));
      assert.match(everything(result), /elitea_pat_\[hidden\]/);
    }
  });
});

test("key: token and login refuse while the key is set, and print nothing", async () => {
  await inWorld({}, async (w) => {
    const env = await keyed(w);
    for (const command of ["token", "login"]) {
      const result = await run({ env }, command);
      assert.equal(result.code, 2, command);
      assert.equal(result.out, "");
      assert.ok(!everything(result).includes(KEY));
    }
    assert.deepEqual(await readdir(w.dir), []);
  });
});

test("key: a project the token is not bound to is the server's refusal, and the command does not move to another project", async () => {
  await inWorld({}, async (w) => {
    const env = await keyed(w);
    const inner = w.deployment.intercept;
    w.deployment.intercept = async (req, res) => {
      if (req.url.includes(OTHER_PROJECT)) {
        json(res, 403, { error: "project_forbidden", message: "the token is bound to another project" });
        return true;
      }
      return (await inner?.(req, res)) ?? false;
    };
    const result = await run({ env }, "ask", "--project", OTHER_PROJECT, "66c32f2a-cf41-4b52-9e60-419965a1015e", "hello");
    assert.notEqual(result.code, 0);
    assert.equal(w.deployment.requests.filter((r) => r.url.includes(PROJECT) && r.method === "POST").length, 0, "nothing was written to the default project");
  });
});

test("key: a token that an agent's answer spells over several pieces is hidden in the printed answer, text and --json", async () => {
  const pieces = ["see elitea_pat_aaaa", "bbbb_cc", "ccdddd and the rest"];
  // The answer is put together before anything is printed, and printed in one piece, so the scrub sees all of it.
  for (const args of [[], ["--json"]]) {
    await inWorld({ run: { frames: [...pieces.map(chunk), ...finished(pieces.join(""))] } }, async (w) => {
      const env = await keyed(w);
      const result = await run({ env }, "ask", AGENT, "q", ...args);
      assert.equal(result.code, 0, result.err);
      assert.ok(!everything(result).includes("aaaabbbb"), everything(result));
      assert.ok(!everything(result).includes("ccccdddd"));
      assert.match(result.out, /elitea_pat_\[hidden\]/);
    });
  }
});
