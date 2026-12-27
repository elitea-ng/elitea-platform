import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";

import { SOURCES, collect, problems, run } from "./check-client-contract-major.mjs";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..");
const LOCK_DIR = "services/elitea-main/api/openapi/client-contract";

/** A copy of the files the check reads, with `edit(id, text)` applied to each. */
function plant(edit) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "contract-major-"));
  const copy = (relative, text) => {
    fs.mkdirSync(path.dirname(path.join(dir, relative)), { recursive: true });
    fs.writeFileSync(path.join(dir, relative), text);
  };
  for (const [id, source] of Object.entries(SOURCES)) {
    copy(source.file, edit(id, fs.readFileSync(path.join(ROOT, source.file), "utf8")));
  }
  for (const name of fs.readdirSync(path.join(ROOT, LOCK_DIR))) {
    copy(`${LOCK_DIR}/${name}`, fs.readFileSync(path.join(ROOT, LOCK_DIR, name), "utf8"));
  }
  return dir;
}

describe("the current tree", () => {
  it("has one contract major in every place, and reads all of them", () => {
    assert.deepEqual(run(ROOT), []);
    const rows = collect(ROOT);
    assert.deepEqual(rows.map((row) => row.id).sort(), ["desktop", "golden", "lock", "mobile", "server", "spec"]);
    assert.ok(rows.every((row) => Number.isInteger(row.major)));
  });
});

describe("a planted difference", () => {
  it("fails when the mobile app accepts another major, and names both numbers and files", () => {
    const dir = plant((id, text) => (id === "mobile" ? text.replace(/SUPPORTED_CONTRACT_MAJOR = \d+/, "SUPPORTED_CONTRACT_MAJOR = 1") : text));
    const found = run(dir);
    assert.ok(found.length > 0);
    const text = found.join("\n");
    assert.match(text, /not the same everywhere/);
    assert.match(text, /1 {2}the mobile app/);
    assert.match(text, /apps\/elitea-mobile\/src\/api\/discovery\.ts/);
    assert.match(text, /2 {2}the server/);
  });

  it("fails when the desktop app accepts another major", () => {
    const dir = plant((id, text) => (id === "desktop" ? text.replace(/SUPPORTED_CONTRACT_MAJOR: u64 = \d+/, "SUPPORTED_CONTRACT_MAJOR: u64 = 1") : text));
    assert.match(run(dir).join("\n"), /1 {2}the desktop app/);
  });

  it("fails when the server moves to the next major alone", () => {
    const dir = plant((id, text) => (id === "server" ? text.replace(/ClientContract = "\d+\.\d+"/, 'ClientContract = "3.0"') : text));
    const text = run(dir).join("\n");
    assert.match(text, /3 {2}the server/);
    // The server has no lock of major 3 either.
    assert.match(text, /v3\.lock\.json: cannot be read/);
  });

  it("fails when the discovery document the apps read is not rewritten", () => {
    const dir = plant((id, text) => (id === "golden" ? text.replace(/"client_contract": "\d+\.\d+"/, '"client_contract": "1.9"') : text));
    assert.match(run(dir).join("\n"), /1 {2}the discovery document/);
  });

  it("is not satisfied by a source that holds no number", () => {
    const dir = plant((id, text) => (id === "desktop" ? text.replace(/SUPPORTED_CONTRACT_MAJOR/g, "SOMETHING_ELSE") : text));
    assert.match(run(dir).join("\n"), /discovery\.rs: holds no contract major version/);
  });

  it("is not satisfied by a file that is gone", () => {
    const dir = plant((_id, text) => text);
    fs.rmSync(path.join(dir, SOURCES.mobile.file));
    assert.match(run(dir).join("\n"), /discovery\.ts: cannot be read/);
  });
});

describe("problems", () => {
  it("is empty for rows that agree and non-empty for rows that do not", () => {
    const row = (id, major) => ({ id, label: id, file: `${id}.x`, major });
    assert.deepEqual(problems([row("a", 2), row("b", 2)]), []);
    assert.ok(problems([row("a", 2), row("b", 1)]).length > 0);
  });
});
