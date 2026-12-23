// The helper configs of the docs page, taken from the page itself and run.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { chmod, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { inWorld, type World } from "./support/world.ts";

const PAGE = join(import.meta.dirname, "..", "..", "elitea-docs", "src", "content", "docs", "integrations", "apps", "elitea-cli.mdx");
const CLI = join(import.meta.dirname, "..", "src", "cli.ts");

async function block(lang: string, containing: string): Promise<string> {
  const text = await readFile(PAGE, "utf8");
  for (const m of text.matchAll(new RegExp("```" + lang + "\\n([\\s\\S]*?)```", "g"))) {
    if (m[1].includes(containing)) return m[1];
  }
  throw new Error(`the docs page has no ${lang} block with ${containing}`);
}

/** A directory with an `elitea` executable on the PATH, as an installed package would give. */
async function withCommandOnPath(w: World): Promise<NodeJS.ProcessEnv> {
  const shim = join(w.dir, "elitea");
  await writeFile(shim, `#!/bin/sh\nexec "${process.execPath}" --import tsx "${CLI}" "$@"\n`);
  await chmod(shim, 0o755);
  return { ...process.env, ...w.env, PATH: `${w.dir}:${process.env.PATH ?? ""}`, NODE_OPTIONS: "" };
}

test("Claude Code: the apiKeyHelper of the docs prints one printable token of at most 16384 characters and nothing else", { skip: process.platform === "win32" }, async () => {
  const settings = JSON.parse(await block("json", "apiKeyHelper"));
  assert.equal(typeof settings.apiKeyHelper, "string");
  assert.match(settings.env.ANTHROPIC_BASE_URL, /^https:\/\/.+\/llm$/);
  await inWorld({}, async (w) => {
    await w.signIn();
    const env = await withCommandOnPath(w);
    // Claude Code runs the setting through a shell.
    const result = spawnSync("sh", ["-c", settings.apiKeyHelper], { env, encoding: "utf8" });
    assert.equal(result.status, 0, result.stderr);
    const token = (await w.session()).credentials.access;
    assert.equal(result.stdout.trim(), token);
    assert.match(result.stdout.trim(), /^[\x21-\x7e]{1,16384}$/, "one token of printable ASCII, no spaces");
    assert.equal(result.stdout.trim().split("\n").length, 1);
    // The variant the docs suggest for a long cache time is accepted and still prints only the token.
    const long = spawnSync("sh", ["-c", "elitea token --min-valid 600"], { env, encoding: "utf8" });
    assert.equal(long.status, 0, long.stderr);
    assert.match(long.stdout, /^[\x21-\x7e]+\n$/);
    // Signed out, the helper fails (non-zero) and prints no token for Claude Code to send.
    const out = spawnSync("sh", ["-c", settings.apiKeyHelper], { env: { ...env, ELITEA_CONFIG_DIR: join(w.dir, "nobody") }, encoding: "utf8" });
    assert.notEqual(out.status, 0);
    assert.equal(out.stdout, "");
  });
});

test("Codex: the auth table of the docs names a command that prints the token on standard output", { skip: process.platform === "win32" }, async () => {
  const toml = await block("toml", "model_providers.elitea.auth");
  const auth = /\[model_providers\.elitea\.auth\]\n([\s\S]*)$/.exec(toml)![1];
  const command = /^command = "([^"]+)"$/m.exec(auth)![1];
  const args = JSON.parse(/^args = (\[.*\])$/m.exec(auth)![1]) as string[];
  const timeout = Number(/^timeout_ms = (\d+)$/m.exec(auth)![1]);
  const refresh = Number(/^refresh_interval_ms = (\d+)$/m.exec(auth)![1]);
  assert.ok(refresh < 15 * 60_000, "refreshed before a 15 minute token ends");
  assert.match(toml, /^base_url = "https:\/\/.+\/llm\/v1"$/m);
  assert.match(toml, /^wire_api = "responses"$/m);
  assert.match(toml, /^model_provider = "elitea"$/m);
  await inWorld({}, async (w) => {
    await w.signIn();
    const env = await withCommandOnPath(w);
    // Codex runs the program with its arguments, without a shell.
    const result = spawnSync(command, args, { env, encoding: "utf8", timeout });
    assert.equal(result.status, 0, result.stderr);
    assert.equal(result.stdout, `${(await w.session()).credentials.access}\n`);
  });
});
