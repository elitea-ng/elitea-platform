import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { CACHE_VARIABLES, dockerArgs, expectedVersions, smokeScript, verify } from "./factory-runner-smoke.mjs";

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
  for (const needle of ["go version", "rustc --version", "node --version", "pnpm --version", "go build", "go run", "go test", "cargo build", "cargo clippy", "cargo fmt --check"]) {
    assert.ok(script.includes(needle), needle);
  }
});

test("the builds run under the runner's own environment, not a copy of it", () => {
  const script = smokeScript();
  assert.match(script, /elitea-workspace-runner env /);
  assert.match(script, /env -i /);
  // No cache variable is set by hand: every one comes from `env`.
  for (const name of CACHE_VARIABLES) assert.doesNotMatch(script, new RegExp(`export ${name}|${name}=`), name);
  // And the runner does set each of them (the source that environment_from lives in).
  const shell = readFileSync(new URL("../../libs/rust/local-tools/src/shell.rs", import.meta.url), "utf8");
  for (const name of CACHE_VARIABLES) assert.ok(shell.includes(`"${name}"`), `shell.rs no longer sets ${name}`);
  // The runner binary has the `env` command the script calls.
  const main = readFileSync(new URL("../../libs/rust/workspace-runner/src/main.rs", import.meta.url), "utf8");
  assert.match(main, /"env" =>/);
});

test("a missing version or a program that did not run is a problem", () => {
  const expected = { go: "1.27.5", rust: "1.99.1", node: "26", pnpm: "12.30.1" };
  const good = [
    "user: 10001:10001", "go version go1.27.5 linux/amd64", `rustc ${expected.rust} (abc 2026-01-01)`,
    "v26.15.1", "pnpm: 12.30.1", "go-ok", "ok  \tsmoke\t0.1s", "rust-ok build-script-ok", "clippy-ok", "rustfmt-ok", "node-ok",
    ...CACHE_VARIABLES.map((name) => `cache ${name} on the workspace volume`),
  ].join("\n");
  assert.deepEqual(verify(good, expected), []);
  assert.deepEqual(verify(good.replace("rust-ok build-script-ok", ""), expected), ["missing: the compiled Rust program ran, with its build script"]);
  assert.deepEqual(verify(good.replace(`rustc ${expected.rust}`, "rustc unknown"), expected), [`missing: rustc ${expected.rust}`]);
});
