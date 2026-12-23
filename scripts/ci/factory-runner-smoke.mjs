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
// The environment of the builds is the runner's own: `elitea-workspace-runner
// env` prints what a command gets (libs/rust/workspace-runner, from
// libs/rust/local-tools/src/shell.rs environment_from), and the smoke runs
// its builds under `env -i` with exactly that. A cache that only works with
// a variable the runner never sets fails here.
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
const GO_TEST = 'package main\\nimport "testing"\\nfunc TestSmoke(t *testing.T) { t.Log("go-test-ok") }\\n';
// Written as rustfmt writes them: the smoke runs `cargo fmt --check` on them.
const RUST_PROGRAM = 'fn main() {\\n    println!("rust-ok {}", env!("SMOKE_BUILD"));\\n}\\n';
const RUST_BUILD = 'fn main() {\\n    println!("cargo:rustc-env=SMOKE_BUILD=build-script-ok");\\n}\\n';

/** The cache variables the runner sets for a container's commands, and what they must sit under. */
export const CACHE_ROOT = "/workspace/.git/elitea-cache/";
export const CACHE_VARIABLES = ["GOCACHE", "GOMODCACHE", "GOTMPDIR", "CARGO_HOME", "npm_config_cache", "npm_config_store_dir", "XDG_CACHE_HOME"];

/**
 * The script that runs inside the container. Nothing here sets a variable of
 * the runner's: the environment of the build steps is what
 * `elitea-workspace-runner env` prints (the library's `command_environment`,
 * the one `run_command` uses), handed to `env -i`, so the smoke runs the
 * builds exactly as a cloud turn would.
 */
export function smokeScript() {
  const inner = [
    "set -eu",
    // `env` only prints. A session creates these two directories before its
    // first command (libs/rust/local-tools/src/shell.rs: temp_dir, and GOTMPDIR
    // because `go` does not create it), so the smoke creates the same two.
    "mkdir -p \"$TMPDIR\" \"$GOTMPDIR\"",
    "for name in " + CACHE_VARIABLES.join(" ") + "; do",
    "  eval \"value=\\${$name}\"",
    "  case \"$value\" in",
    `    ${CACHE_ROOT}*) echo "cache $name on the workspace volume" ;;`,
    "    *) echo \"cache $name is $value, not on the workspace volume\" >&2; exit 1 ;;",
    "  esac",
    "done",
    // The premise of GOTMPDIR: what runs from /tmp is refused here.
    "cp /bin/true \"$TMPDIR/probe\"",
    "if \"$TMPDIR/probe\" 2>/dev/null; then echo \"tmp-exec: allowed\"; else echo \"tmp-exec: refused (noexec)\"; fi",
    "echo \"user: $(id -u):$(id -g)\"",
    "go version",
    "rustc --version",
    "node --version",
    "echo \"pnpm: $(pnpm --version)\"",
    // Go: compile, run, and test. `go run` and `go test` execute what they
    // build from GOTMPDIR, which must not be the noexec /tmp.
    "mkdir -p /workspace/go-smoke && cd /workspace/go-smoke",
    "printf 'module smoke\\n\\ngo 1.21\\n' > go.mod",
    `printf '${GO_PROGRAM}' > main.go`,
    `printf '${GO_TEST}' > main_test.go`,
    "go build -o smoke .",
    "./smoke",
    "go run .",
    "go test ./...",
    // Rust: rustc, cargo, the linker, a build script (it is executed), clippy
    // and rustfmt. No dependency, so nothing is fetched.
    "mkdir -p /workspace/rust-smoke/src && cd /workspace/rust-smoke",
    "printf '[package]\\nname = \"smoke\"\\nversion = \"0.0.0\"\\nedition = \"2021\"\\nbuild = \"build.rs\"\\n' > Cargo.toml",
    `printf '${RUST_BUILD}' > build.rs`,
    `printf '${RUST_PROGRAM}' > src/main.rs`,
    "cargo build --offline --quiet",
    "./target/debug/smoke",
    "cargo clippy --offline --quiet -- -D warnings && echo clippy-ok",
    "cargo fmt --check && echo rustfmt-ok",
    // Node and the package managers start, and node runs a script.
    "node -e 'console.log(\"node-ok\")'",
    "npm --version",
    "echo \"npm cache: $(npm config get cache)\"",
  ].join("\n");
  return [
    "git init -q /workspace",
    "cat > /workspace/inner.sh <<'INNER'",
    inner,
    "INNER",
    // The runner's own environment for a command, as NUL-separated NAME=value.
    "elitea-workspace-runner env --root /workspace --data-dir /tmp/elitea-runner |" +
      " xargs -0 sh -c 'exec env -i \"$@\" /bin/sh /workspace/inner.sh' sh",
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
    ["ok  \tsmoke", "go test passed"],
    ["rust-ok build-script-ok", "the compiled Rust program ran, with its build script"],
    ["clippy-ok", "cargo clippy passed"],
    ["rustfmt-ok", "cargo fmt --check passed"],
    ...CACHE_VARIABLES.map((name) => [`cache ${name} on the workspace volume`, `${name} on the workspace volume`]),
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
