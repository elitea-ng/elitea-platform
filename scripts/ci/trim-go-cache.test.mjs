// Scenarios for trim-go-cache.mjs: the zips go, everything the go command reads stays.

import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";

import { main, trimModuleZips } from "./trim-go-cache.mjs";

function fixture(callback) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "gomod-"));
  try {
    const dl = path.join(dir, "cache", "download", "golang.org", "x", "text", "@v");
    fs.mkdirSync(dl, { recursive: true });
    for (const [name, size] of [["v0.14.0.zip", 1000], ["v0.14.0.mod", 10], ["v0.14.0.info", 10], ["v0.14.0.ziphash", 10], ["v0.14.0.lock", 0], ["list", 5]]) fs.writeFileSync(path.join(dl, name), Buffer.alloc(size));
    const tree = path.join(dir, "golang.org", "x", "text@v0.14.0");
    fs.mkdirSync(tree, { recursive: true });
    fs.writeFileSync(path.join(tree, "keep.zip"), "a fixture file of the extracted tree that happens to end in .zip");
    return callback(dir, dl, tree);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

test("the downloaded zips go; the metadata the go command reads and the extracted tree stay", () => {
  fixture((dir, dl, tree) => {
    assert.deepEqual(trimModuleZips(dir), { files: 1, bytes: 1000 });
    assert.deepEqual(fs.readdirSync(dl).sort(), ["list", "v0.14.0.info", "v0.14.0.lock", "v0.14.0.mod", "v0.14.0.ziphash"]);
    assert.ok(fs.existsSync(path.join(tree, "keep.zip")), "a .zip outside cache/download is source, not a download");
  });
});

test("a second run, and a module cache that is not there, remove nothing and do not fail", () => {
  fixture((dir) => {
    trimModuleZips(dir);
    assert.deepEqual(trimModuleZips(dir), { files: 0, bytes: 0 });
  });
  assert.deepEqual(trimModuleZips(path.join(os.tmpdir(), "no-such-gomod-cache")), { files: 0, bytes: 0 });
});

test("the cache is GOMODCACHE unless an argument names it, and the report says how much went", () => {
  fixture((dir) => {
    const lines = [];
    assert.equal(main([], { env: { GOMODCACHE: dir }, log: (l) => lines.push(l) }), 0);
    assert.match(lines[0], /removed 1 module zip\(s\), 0 MiB, from /);
  });
});
