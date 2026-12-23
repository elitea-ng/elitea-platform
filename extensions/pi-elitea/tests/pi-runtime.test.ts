/**
 * The extension inside Pi's real ModelRuntime. Pi asks a provider for its cached models, without
 * network, after every login and before every network refresh. A provider that throws there
 * breaks the login message and never gets to the network.
 */
import assert from "node:assert/strict";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { ModelRuntime } from "@earendil-works/pi-coding-agent";
import { registerElitea } from "../src/extension.ts";
import { until } from "./support/pi.ts";
import { json, startStub } from "./support/stub.ts";

const interaction = { prompt: async () => { throw new Error("no prompt expected"); }, notify: () => {} } as never;

/** A deployment with a personal access token, and a Pi agent directory that names it. */
async function scene(body: (s: { origin: string; lists: () => number; start: (settle?: boolean) => Promise<ModelRuntime>; point: (origin: string) => Promise<void>; dir: string }) => Promise<void>): Promise<void> {
  const dir = await mkdtemp(join(tmpdir(), "pi-elitea-runtime-"));
  const saved = { key: process.env.ELITEA_API_KEY, origin: process.env.ELITEA_ORIGIN };
  delete process.env.ELITEA_API_KEY;
  delete process.env.ELITEA_ORIGIN;
  let lists = 0;
  const stub = await startStub((req, res) => {
    if (req.url === "/llm/v1/models") {
      lists++;
      return json(res, 200, { data: [{ id: "large" }, { id: "small" }] });
    }
    return json(res, 404, { error: "not found" });
  });
  const point = (origin: string) => writeFile(join(dir, "models.json"), JSON.stringify({ providers: { elitea: { baseUrl: `${origin}/llm/v1/`, apiKey: "pat-1" } } }));
  /** What one start of Pi does: a new runtime, a new extension, the same files. */
  const start = async (settle = true) => {
    const runtime = await ModelRuntime.create({ authPath: join(dir, "auth.json"), modelsPath: join(dir, "models.json"), modelsStorePath: join(dir, "models-store.json") });
    // Pi starts a refresh of its own when a provider registers, and does not wait for it. The tests do.
    const refresh = runtime.refresh.bind(runtime);
    let registered: Promise<unknown> = Promise.resolve();
    runtime.refresh = (options) => { const run = refresh(options); registered = run; return run; };
    registerElitea({ registerProvider: (id: string, config: never) => runtime.registerProvider(id, config), on: () => {} } as never, () => dir);
    if (settle) await registered;
    return runtime;
  };
  try {
    await point(stub.origin);
    await body({ origin: stub.origin, lists: () => lists, start, point, dir });
  } finally {
    if (saved.key !== undefined) process.env.ELITEA_API_KEY = saved.key;
    if (saved.origin !== undefined) process.env.ELITEA_ORIGIN = saved.origin;
    await stub.close();
    await rm(dir, { recursive: true, force: true });
  }
}
const ids = (runtime: ModelRuntime) => runtime.getModels("elitea").map((model) => model.id).sort();

test("runtime: the first login succeeds with no cached models, and the refresh after it loads them", async () => {
  await scene(async (s) => {
    const runtime = await s.start();
    await runtime.login("elitea", "oauth", interaction);
    const result = await runtime.refresh({ allowNetwork: true, providers: ["elitea"] });
    assert.deepEqual([...result.errors.values()].map(String), []);
    assert.equal(s.lists(), 1);
    assert.deepEqual(ids(runtime), ["large", "small"]);
  });
});

test("runtime: the next start has the models before any network call", async () => {
  await scene(async (s) => {
    const first = await s.start();
    await first.login("elitea", "oauth", interaction);
    await first.refresh({ allowNetwork: true, providers: ["elitea"] });
    const calls = s.lists();
    const second = await s.start();
    assert.deepEqual(ids(second), ["large", "small"]);
    assert.equal(s.lists(), calls, "no request");
    assert.doesNotMatch(await readFile(join(s.dir, "models-store.json"), "utf8"), /pat-1|Bearer/);
  });
});

test("runtime: the cached models of one deployment are not used for another", async () => {
  await scene(async (s) => {
    const first = await s.start();
    await first.login("elitea", "oauth", interaction);
    await first.refresh({ allowNetwork: true, providers: ["elitea"] });
    await s.point("http://127.0.0.1:9");
    const second = await s.start();
    const result = await second.refresh({ allowNetwork: false, providers: ["elitea"] });
    assert.deepEqual([...result.errors.values()].map(String), []);
    assert.deepEqual(ids(second), []);
  });
});

test("runtime: the models in memory are not used after the deployment changes, nor after a new sign-in", async () => {
  await scene(async (s) => {
    const runtime = await s.start();
    await runtime.login("elitea", "oauth", interaction);
    await runtime.refresh({ allowNetwork: true, providers: ["elitea"] });
    assert.deepEqual(ids(runtime), ["large", "small"]);
    // Another person signs in: the list of the first one is not theirs.
    await runtime.login("elitea", "oauth", interaction);
    assert.deepEqual(ids(runtime), []);
    await runtime.refresh({ allowNetwork: true, providers: ["elitea"] });
    assert.deepEqual(ids(runtime), ["large", "small"]);
    // The old address must not get the token of the new deployment, also when that one does not answer.
    await s.point("http://127.0.0.1:9");
    await runtime.refresh({ allowNetwork: true, providers: ["elitea"] });
    assert.deepEqual(ids(runtime), []);
  });
});

test("runtime: a login while Pi still refreshes in the background ends with the models", async () => {
  await scene(async (s) => {
    const runtime = await s.start(false);
    await runtime.login("elitea", "oauth", interaction);
    await runtime.refresh({ allowNetwork: true, providers: ["elitea"] });
    await until(() => ids(runtime).length === 2, "both models");
  });
});
