#!/usr/bin/env node
// Smoke test of the workspace-runner image with build tools (#3879), run
// against a built image: node scripts/ci/factory-runner-smoke.mjs <image>
//
// It runs the image the way the cloud executor does (the pod template in
// services/elitea-worker-rust/src/sandbox/workspace_run.rs and its Docker
// plan): uid 10001, a READ-ONLY root file system, every capability dropped,
// no network, a writable /workspace volume and a /tmp tmpfs that is noexec.
// A toolchain that only prints its version can still lack a linker or a
// writable cache, so after the four version commands it COMPILES and runs a
// tiny Go program and a tiny Rust program, and loads a Node module.
//
// The expected versions are the repository's pins, read here, never typed
// again: go.work, rust-toolchain.toml, the node tag and pnpm's version in
// libs/rust/workspace-runner/Containerfile.factory.
//
// The environment is the one the runner gives a command: it clears the
// environment and keeps PATH and HOME, then sets TMPDIR and GOCACHE under its
// data directory (libs/rust/local-tools/src/shell.rs, environment_from). The
// smoke sets exactly those, so a cache that only works with a variable the
// runner never sets fails here.
import { spawnSync } from "node:child_process";
import { appendFileSync, readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.join(path.dirname(fileURLToPath(import.meta.url)), "..", "..");

/** The versions the image must report, from the repository's pins. */
export function expectedVersions(read = (file) => readFileSync(path.join(root, file), "utf8")) {
  const go = /^go\s+(\d+\.\d+\.\d+)\s*$/m.exec(read("go.work"))?.[1];
  const rust = /^channel\s*=\s*"(\d+\.\d+\.\d+)"/m.exec(read("rust-toolchain.toml"))?.[1];
  const factory = read("libs/rust/workspace-runner/Containerfile.factory");
  const node = /^FROM node:(\d+)-/m.exec(factory)?.[1];
  const pnpm = /^ARG PNPM_VERSION=(\d+\.\d+\.\d+)$/m.exec(factory)?.[1];
  const missing = Object.entries({ go, rust, node, pnpm }).filter(([, value]) => !value).map(([name]) => name);
  if (missing.length > 0) throw new Error(`could not read the pinned version of ${missing.join(", ")}`);
  return { go, rust, node, pnpm };
}

/** `docker run` arguments: the executor's confinement around one shell script. */
export function dockerArgs(image, script) {
  return [
    "run", "--rm",
    "--user", "10001:10001",
    "--read-only",
    "--cap-drop", "ALL",
    "--security-opt", "no-new-privileges:true",
    "--network", "none",
    "--pids-limit", "512",
    "--memory", "4g",
    // The workspace volume is disk-backed and exec; /tmp is the tmpfs of
    // workspace_run.rs's Docker plan (noexec, owned by the runner's uid).
    "--mount", "type=volume,target=/workspace",
    "--tmpfs", "/tmp:rw,nosuid,nodev,noexec,size=512m,uid=10001,gid=10001,mode=0700",
    "--workdir", "/workspace",
    "--env", "HOME=/home/elitea",
    "--entrypoint", "/bin/sh",
    image, "-ec", script,
  ];
}

const GO_PROGRAM = 'package main\\nimport "fmt"\\nfunc main() { fmt.Println("go-ok") }\\n';
const RUST_PROGRAM = 'fn main() { println!("rust-ok"); }\\n';

/** The script that runs inside the container. */
export function smokeScript() {
  return [
    // What the runner sets for a command (shell.rs environment_from).
    "export TMPDIR=/tmp/elitea-runner/tmp",
    "mkdir -p \"$TMPDIR\"",
    "export GOCACHE=\"$TMPDIR/build-cache/go\"",
    "echo \"user: $(id -u):$(id -g)\"",
    "go version",
    "rustc --version",
    "node --version",
    "echo \"pnpm: $(pnpm --version)\"",
    // A Go program: compiler, linker and a cache that is writable. Built
    // into the workspace, because /tmp is noexec.
    "mkdir -p /workspace/go-smoke && cd /workspace/go-smoke",
    "printf 'module smoke\\n\\ngo 1.21\\n' > go.mod",
    `printf '${GO_PROGRAM}' > main.go`,
    "go build -o smoke .",
    "./smoke",
    // A Rust program: rustc, cargo and the system linker. No dependency, so
    // nothing is fetched and no registry cache is written.
    "mkdir -p /workspace/rust-smoke/src && cd /workspace/rust-smoke",
    "printf '[package]\\nname = \"smoke\"\\nversion = \"0.0.0\"\\nedition = \"2021\"\\n' > Cargo.toml",
    `printf '${RUST_PROGRAM}' > src/main.rs`,
    "CARGO_TARGET_DIR=/workspace/rust-smoke/target cargo build --offline --quiet",
    "/workspace/rust-smoke/target/debug/smoke",
    // Node and the package managers start, and node runs a script.
    "node -e 'console.log(\"node-ok\")'",
    "npm --version",
  ].join("\n");
}

/** Problems with the container's output, against the pinned versions. */
export function verify(output, expected) {
  const need = [
    ["user: 10001:10001", "the image runs as uid 10001"],
    [`go version go${expected.go} `, `go ${expected.go}`],
    [`rustc ${expected.rust} `, `rustc ${expected.rust}`],
    [`v${expected.node}.`, `node ${expected.node}.x`],
    [`pnpm: ${expected.pnpm}`, `pnpm ${expected.pnpm}`],
    ["go-ok", "the compiled Go program ran"],
    ["rust-ok", "the compiled Rust program ran"],
    ["node-ok", "node ran a script"],
  ];
  return need.filter(([text]) => !output.includes(text)).map(([, what]) => `missing: ${what}`);
}

function main() {
  const image = process.argv[2];
  if (!image) {
    console.error("usage: factory-runner-smoke.mjs <image>");
    process.exit(2);
  }
  const expected = expectedVersions();
  const run = spawnSync("docker", dockerArgs(image, smokeScript()), { encoding: "utf8" });
  const output = `${run.stdout ?? ""}${run.stderr ?? ""}`;
  process.stdout.write(output);
  const problems = verify(output, expected);
  if (run.status !== 0) problems.unshift(`the smoke script exited ${run.status}`);
  const summary = process.env.GITHUB_STEP_SUMMARY;
  if (summary) {
    const inspect = spawnSync("docker", ["image", "inspect", "--format", "{{.Id}} {{.Size}}", image], { encoding: "utf8" });
    appendFileSync(summary, [
      `### ${image}`,
      "",
      "| | |",
      "|---|---|",
      `| go / rust / node / pnpm | ${expected.go} / ${expected.rust} / ${expected.node}.x / ${expected.pnpm} |`,
      `| image id and size | ${(inspect.stdout ?? "").trim()} |`,
      `| result | ${problems.length === 0 ? "passed" : "failed"} |`,
      "",
    ].join("\n"));
  }
  for (const problem of problems) console.error(`::error::${image}: ${problem}`);
  if (problems.length > 0) process.exit(1);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) main();
