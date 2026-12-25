// chart-schemas.mjs: the folder check, the renewal, and what the stored form drops.
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";

import { FOLDER, problems, readSources, update, withoutDescriptions } from "./chart-schemas.mjs";

const COMMIT = "a".repeat(40);
const reply = (body) => async () => ({ ok: true, text: async () => JSON.stringify(body) });

function folder(t, files = { "thing-v1.json": "" }) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "chart-schemas-"));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const source = { name: "Test", folder: "k", commit: COMMIT, url: "https://schemas.invalid/{commit}/{file}", licence: "MIT", files };
  fs.writeFileSync(path.join(dir, "sources.json"), JSON.stringify({ sources: [source] }));
  return dir;
}

test("the folder of the repository is as sources.json lists it", () => {
  assert.deepEqual(problems(), []);
});

test("only description texts are dropped: a field named description, and data, stay", () => {
  const schema = {
    description: "text",
    required: ["description"],
    properties: { description: { type: "string", description: "text" }, a: { enum: [{ description: "data" }], default: { description: "data" } } },
    anyOf: [{ description: "text", type: "null" }],
  };
  assert.deepEqual(withoutDescriptions(schema), {
    required: ["description"],
    properties: { description: { type: "string" }, a: { enum: [{ description: "data" }], default: { description: "data" } } },
    anyOf: [{ type: "null" }],
  });
});

test("update downloads from the pinned commit, records the digest and removes what is not listed", async (t) => {
  const dir = folder(t);
  fs.mkdirSync(path.join(dir, "k"));
  fs.writeFileSync(path.join(dir, "k", "old.json"), "{}");
  const asked = [];
  await update(dir, async (url) => {
    asked.push(url);
    return reply({ type: "object" })();
  });
  assert.deepEqual(asked, [`https://schemas.invalid/${COMMIT}/thing-v1.json`]);
  assert.match(readSources(dir).sources[0].files["thing-v1.json"], /^[0-9a-f]{64}$/);
  assert.deepEqual(problems(dir), []);
});

test("a failed download changes nothing", async (t) => {
  const dir = folder(t, { "a.json": "", "b.json": "" });
  const before = fs.readFileSync(path.join(dir, "sources.json"), "utf8");
  let calls = 0;
  await assert.rejects(update(dir, async () => (++calls === 1 ? reply({})() : { ok: false, status: 503 })), /HTTP 503/);
  assert.equal(fs.readFileSync(path.join(dir, "sources.json"), "utf8"), before);
  assert.deepEqual(fs.readdirSync(dir), ["sources.json"]);
});

test("a missing, a changed and an unlisted file each fail the check", async (t) => {
  const dir = folder(t);
  assert.match(problems(dir).join("\n"), /thing-v1\.json: listed, but not in the folder/);
  await update(dir, reply({ type: "object" }));
  fs.writeFileSync(path.join(dir, "k", "thing-v1.json"), "{}\n");
  fs.writeFileSync(path.join(dir, "k", "extra.json"), "{}\n");
  assert.match(problems(dir).join("\n"), /thing-v1\.json: its content is not the recorded one/);
  assert.match(problems(dir).join("\n"), /extra\.json: in the folder, but not listed/);
});

test("nothing that runs kubeconform names a schema on the network", () => {
  const root = path.resolve(FOLDER, "..", "..", "..");
  const tests = path.join(root, "deploy", "helm", "tests");
  const files = [path.join(root, ".github", "workflows", "helm-lint.yml"), ...fs.readdirSync(tests).filter((f) => f.endsWith(".sh")).map((f) => path.join(tests, f))];
  let read = 0;
  for (const file of files) {
    const text = fs.readFileSync(file, "utf8");
    if (!text.includes("-kubernetes-version") && !text.includes("-schema-location")) continue;
    read += 1;
    assert.doesNotMatch(text, /-schema-location\s+default|raw\.githubusercontent\.com\/\S*schema|CRDs-catalog\//i, file);
    // Without any -schema-location, kubeconform downloads its default one.
    assert.match(text, /-schema-location/, file);
  }
  assert.equal(read, 3);
});
