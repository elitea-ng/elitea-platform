import { test } from "node:test";
import assert from "node:assert/strict";
import { dockerArgs, expectedVersions, smokeScript, verify } from "./factory-runner-smoke.mjs";

test("the pinned versions come from the repository", () => {
  const expected = expectedVersions();
  for (const value of Object.values(expected)) assert.match(value, /^\d+(\.\d+){0,2}$/);
  assert.throws(() => expectedVersions(() => ""), /could not read the pinned version of go, rust, node, pnpm/);
});

test("the container is confined as the executor confines a run", () => {
  const args = dockerArgs("image:tag", "true").join(" ");
  assert.match(args, /--user 10001:10001/);
  assert.match(args, /--read-only/);
  assert.match(args, /--cap-drop ALL/);
  assert.match(args, /--network none/);
  assert.match(args, /--tmpfs \/tmp:rw,nosuid,nodev,noexec/);
  assert.doesNotMatch(args, /--privileged|--user root|--user 0/);
});

test("the script compiles with Go and Rust, not only prints versions", () => {
  const script = smokeScript();
  for (const needle of ["go version", "rustc --version", "node --version", "pnpm --version", "go build", "cargo build", "GOCACHE"]) {
    assert.ok(script.includes(needle), needle);
  }
});

test("a missing version or a program that did not run is a problem", () => {
  const expected = { go: "1.27.5", rust: "1.99.1", node: "26", pnpm: "12.30.1" };
  const good = [
    "user: 10001:10001", "go version go1.27.5 linux/amd64", "rustc 1.99.1 (abc 2026-01-01)",
    "v26.15.1", "pnpm: 12.30.1", "go-ok", "rust-ok", "node-ok",
  ].join("\n");
  assert.deepEqual(verify(good, expected), []);
  assert.deepEqual(verify(good.replace("rust-ok", ""), expected), ["missing: the compiled Rust program ran"]);
  assert.deepEqual(verify(good.replace("rustc 1.99.1", "rustc 1.98.0"), expected), ["missing: rustc 1.99.1"]);
});
