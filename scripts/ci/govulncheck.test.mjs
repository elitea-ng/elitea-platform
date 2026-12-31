// Scenarios for govulncheck.mjs: go.work's modules plus the gateway, the coverage
// of every tracked go.mod, the allowlist, and the repository's own tree.

import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";

import { DOWNLOAD_ATTEMPTS, GATEWAY, MINIMUM_MODULES, SCAN_ATTEMPTS, allowlistProblems, coverage, databaseFetchFailed, download, findings, main, scan, workModules } from "./govulncheck.mjs";

const root = path.resolve(import.meta.dirname, "..", "..");
const goWork = (dirs) => `go 1.26.9\n\nuse (\n${dirs.map((d) => `\t./${d}`).join("\n")}\n)\n`;
const dirs = Array.from({ length: MINIMUM_MODULES }, (_, i) => `libs/m${i}`);

test("go.work's use block is read, one directory per line", () => {
  assert.deepEqual(workModules(goWork(["a/b", "c"])), ["a/b", "c"]);
  assert.deepEqual(workModules("go 1.26\nuse ./x\n"), ["x"]);
});

test("every tracked go.mod is scanned or excluded; the gateway is always scanned with GOWORK=off", () => {
  const tracked = [...dirs.map((d) => `${d}/go.mod`), `${GATEWAY}/go.mod`, "libs/rust/local-tools/tests/fixtures/projects/go/go.mod", "scripts/eval/adr/tasks/x/files/go.mod", "tools/loadgen/go.mod"];
  const { modules, problems } = coverage(tracked, goWork(dirs));
  assert.deepEqual(problems, []);
  assert.deepEqual(modules.at(-1), { dir: GATEWAY, workOff: true });
  assert.equal(modules.filter((m) => m.workOff).length, 1);
});

test("a go.mod that is nowhere, and a stale exclusion, fail", () => {
  const tracked = [...dirs.map((d) => `${d}/go.mod`), `${GATEWAY}/go.mod`, "tools/newmod/go.mod"];
  const { problems } = coverage(tracked, goWork(dirs));
  assert.match(problems.join("\n"), /tools\/newmod: a Go module that is neither in go.work/);
  assert.match(problems.join("\n"), /libs\/rust\/local-tools\/tests\/fixtures\/: excluded from govulncheck but holds no tracked go.mod/);
});

test("the text report's GO ids are read", () => {
  assert.deepEqual(findings("Vulnerability #1: GO-2026-0001\n  x\nVulnerability #2: GO-2026-0002\n"), ["GO-2026-0001", "GO-2026-0002"]);
  assert.deepEqual(findings("No vulnerabilities found."), []);
});

test("an allowlist entry needs a reason and a live expiry", () => {
  const today = new Date("2026-11-19T00:00:00Z");
  assert.equal(allowlistProblems([{ id: "GO-1", reason: "r", expires: "2026-12-31" }], today).length, 0);
  assert.equal(allowlistProblems([{ id: "GO-1", reason: "r" }], today).length, 1);
  assert.equal(allowlistProblems([{ id: "GO-1", reason: "r", expires: "2026-01-01" }], today).length, 1);
  assert.equal(allowlistProblems([{ id: "GO-1" }], today).length, 1);
});

test("main fails on a finding, passes an allowlisted one, and scans the gateway with GOWORK=off", () => {
  const tracked = fs.readFileSync(path.join(root, "go.work"), "utf8");
  const mods = workModules(tracked);
  const calls = [];
  const git = { stdout: [...mods.map((d) => `${d}/go.mod`), `${GATEWAY}/go.mod`, "libs/rust/local-tools/tests/fixtures/projects/go/go.mod", "scripts/eval/a/go.mod", "tools/loadgen/go.mod"].join("\n") };
  const mk = (status, text) => (cmd, args, opts) => {
    if (cmd === "git") return git;
    if (cmd === "go") return { status: 0, stdout: "" };
    calls.push({ cwd: opts.cwd, workOff: opts.env.GOWORK });
    return { status, stdout: text };
  };
  const quiet = () => {};
  assert.equal(main({ root, run: mk(0, ""), out: quiet, err: quiet }), 0);
  assert.equal(calls.length, mods.length + 1);
  assert.equal(calls.at(-1).workOff, "off");
  assert.equal(calls[0].workOff, undefined);
  assert.equal(main({ root, run: mk(3, "Vulnerability #1: GO-2099-0001\n"), out: quiet, err: quiet }), 1);
  assert.equal(main({ root, run: mk(1, "boom"), out: quiet, err: quiet }), 1);
});

test("the repository's own go.mod files are all covered", () => {
  const { spawnSync } = process.getBuiltinModule("node:child_process");
  const tracked = String(spawnSync("git", ["ls-files"], { cwd: root, encoding: "utf8", maxBuffer: 1 << 26 }).stdout).split("\n").filter(Boolean);
  assert.deepEqual(coverage(tracked, fs.readFileSync(path.join(root, "go.work"), "utf8")).problems, []);
});

test("GOVULN_SCOPE picks the workspace modules or the gateway", () => {
  const mods = workModules(fs.readFileSync(path.join(root, "go.work"), "utf8"));
  const git = { stdout: [...mods.map((d) => `${d}/go.mod`), `${GATEWAY}/go.mod`, "libs/rust/local-tools/tests/fixtures/projects/go/go.mod", "scripts/eval/a/go.mod", "tools/loadgen/go.mod"].join("\n") };
  const quiet = () => {};
  for (const [scope, want] of [["workspace", mods.length], ["gateway", 1], ["all", mods.length + 1]]) {
    let n = 0;
    const run = (cmd) => (cmd === "git" ? git : cmd === "go" ? { status: 0 } : (n += 1, { status: 0, stdout: "" }));
    assert.equal(main({ root, run, out: quiet, err: quiet, env: { GOVULN_SCOPE: scope } }), 0);
    assert.equal(n, want, scope);
  }
});

test("go mod download runs before each govulncheck, in the same module and GOWORK", () => {
  const mods = workModules(fs.readFileSync(path.join(root, "go.work"), "utf8"));
  const git = { stdout: [...mods.map((d) => `${d}/go.mod`), `${GATEWAY}/go.mod`, "libs/rust/local-tools/tests/fixtures/projects/go/go.mod", "scripts/eval/a/go.mod", "tools/loadgen/go.mod"].join("\n") };
  const order = [];
  const run = (cmd, args, opts) => {
    if (cmd === "git") return git;
    order.push(`${cmd === "go" ? "download" : "scan"} ${opts.cwd} ${opts.env.GOWORK ?? ""}`);
    return { status: 0, stdout: "" };
  };
  const quiet = () => {};
  assert.equal(main({ root, run, out: quiet, err: quiet, env: { GOVULN_SCOPE: "gateway" }, sleep: () => {} }), 0);
  const gw = path.join(root, GATEWAY);
  assert.deepEqual(order, [`download ${gw} off`, `scan ${gw} off`]);
});

test("a download retries with a 10/20/30 s backoff and gives up after four tries", () => {
  const quiet = () => {};
  const waits = [];
  let n = 0;
  const flaky = () => (n += 1, { status: n < 3 ? 1 : 0, stderr: "stream error: INTERNAL_ERROR" });
  assert.equal(download({ dir: GATEWAY, workOff: true }, { root, run: flaky, out: quiet, err: quiet, sleep: (s) => waits.push(s) }), true);
  assert.equal(n, 3);
  assert.deepEqual(waits, [10, 20]);

  const errors = [];
  waits.length = 0;
  n = 0;
  const down = () => (n += 1, { status: 1, stderr: "stream error" });
  assert.equal(download({ dir: GATEWAY, workOff: true }, { root, run: down, out: quiet, err: (m) => errors.push(m), sleep: (s) => waits.push(s) }), false);
  assert.equal(n, DOWNLOAD_ATTEMPTS);
  assert.deepEqual(waits, [10, 20, 30]);
  assert.match(errors.join(), /loading the Go modules failed four times in services\/elitea-llm-gateway/);
});

test("a module whose download fails is not scanned and fails the run", () => {
  const mods = workModules(fs.readFileSync(path.join(root, "go.work"), "utf8"));
  const git = { stdout: [...mods.map((d) => `${d}/go.mod`), `${GATEWAY}/go.mod`, "libs/rust/local-tools/tests/fixtures/projects/go/go.mod", "scripts/eval/a/go.mod", "tools/loadgen/go.mod"].join("\n") };
  let scans = 0;
  const run = (cmd) => (cmd === "git" ? git : cmd === "go" ? { status: 1, stderr: "x" } : (scans += 1, { status: 0 }));
  const quiet = () => {};
  assert.equal(main({ root, run, out: quiet, err: quiet, env: { GOVULN_SCOPE: "gateway" }, sleep: () => {} }), 1);
  assert.equal(scans, 0);
});

const outage = "govulncheck: fetching vulnerabilities: HTTP GET https://vuln.go.dev/ID/GO-2023-2186.json.gz returned unexpected status: 502 Bad Gateway\n";

test("a vulnerability database fetch failure is told apart from a finding and from other errors", () => {
  const retried = [
    outage,
    "govulncheck: fetching vulnerabilities: HTTP GET https://vuln.go.dev/index/db.json.gz returned unexpected status: 503 Service Unavailable",
    "govulncheck: fetching vulnerabilities: HTTP GET https://vuln.go.dev/ID/GO-2023-2186.json.gz returned unexpected status: 429 Too Many Requests",
    'govulncheck: Get "https://vuln.go.dev/index/modules.json.gz": dial tcp: lookup vuln.go.dev on 10.0.0.2:53: no such host',
    'govulncheck: Get "https://vuln.go.dev/index/db.json.gz": unexpected EOF',
    'govulncheck: Get "https://vuln.go.dev/index/db.json.gz": read tcp 10.1.2.3:40000->34.1.2.3:443: read: connection reset by peer',
    'govulncheck: Get "https://vuln.go.dev/index/db.json.gz": context deadline exceeded (Client.Timeout exceeded while awaiting headers)',
    'govulncheck: Get "https://vuln.go.dev/index/db.json.gz": net/http: TLS handshake timeout',
  ];
  for (const r of retried) assert.equal(databaseFetchFailed(r), true, r);
  const notRetried = [
    "govulncheck: fetching vulnerabilities: HTTP GET https://vuln.go.dev/ID/GO-2023-2186.json.gz returned unexpected status: 403 Forbidden",
    "govulncheck: fetching vulnerabilities: HTTP GET https://vuln.go.dev/ID/GO-2023-2186.json.gz returned unexpected status: 404 Not Found",
    "govulncheck: loading packages: boom",
    'govulncheck: Get "https://proxy.golang.org/x/@v/list": unexpected EOF',
    "Vulnerability #1: GO-2099-0001\n",
  ];
  for (const r of notRetried) assert.equal(databaseFetchFailed(r), false, r);
});

test("a database fetch failure is retried with a 10/20/30 s backoff; a finding and other errors are not", () => {
  const quiet = () => {};
  const waits = [];
  let n = 0;
  const flaky = () => (n += 1, n < 3 ? { status: 1, stderr: outage } : { status: 0, stdout: "No vulnerabilities found." });
  assert.equal(scan({ dir: GATEWAY, workOff: true }, { root, run: flaky, out: quiet, sleep: (s) => waits.push(s) }).result.status, 0);
  assert.deepEqual(waits, [10, 20]);

  let tries = 0;
  const down = () => (tries += 1, { status: 1, stderr: outage });
  assert.equal(scan({ dir: GATEWAY, workOff: true }, { root, run: down, out: quiet, sleep: () => {} }).result.status, 1);
  assert.equal(tries, SCAN_ATTEMPTS);

  for (const once of [{ status: 3, stdout: `Vulnerability #1: GO-2099-0001\n${outage}` }, { status: 1, stderr: "boom" }]) {
    let calls = 0;
    scan({ dir: GATEWAY, workOff: true }, { root, run: () => (calls += 1, once), out: quiet, sleep: () => {} });
    assert.equal(calls, 1);
  }
});

test("main passes a module whose database fetch recovers and fails one whose outage lasts", () => {
  const mods = workModules(fs.readFileSync(path.join(root, "go.work"), "utf8"));
  const git = { stdout: [...mods.map((d) => `${d}/go.mod`), `${GATEWAY}/go.mod`, "libs/rust/local-tools/tests/fixtures/projects/go/go.mod", "scripts/eval/a/go.mod", "tools/loadgen/go.mod"].join("\n") };
  const quiet = () => {};
  let n = 0;
  const recovers = (cmd) => (cmd === "git" ? git : cmd === "go" ? { status: 0 } : (n += 1, n === 1 ? { status: 1, stderr: outage } : { status: 0, stdout: "" }));
  assert.equal(main({ root, run: recovers, out: quiet, err: quiet, env: { GOVULN_SCOPE: "gateway" }, sleep: () => {} }), 0);
  const lasts = (cmd) => (cmd === "git" ? git : cmd === "go" ? { status: 0 } : { status: 1, stderr: outage });
  const errors = [];
  assert.equal(main({ root, run: lasts, out: quiet, err: (m) => errors.push(m), env: { GOVULN_SCOPE: "gateway" }, sleep: () => {} }), 1);
  assert.match(errors.join("\n"), /could not reach the vulnerability database/);
  assert.doesNotMatch(errors.join("\n"), /no finding parsed/);
});

test("once one module's outage lasted, later modules get a single attempt", () => {
  const mods = workModules(fs.readFileSync(path.join(root, "go.work"), "utf8"));
  const git = { stdout: [...mods.map((d) => `${d}/go.mod`), `${GATEWAY}/go.mod`, "libs/rust/local-tools/tests/fixtures/projects/go/go.mod", "scripts/eval/a/go.mod", "tools/loadgen/go.mod"].join("\n") };
  const quiet = () => {};
  let scans = 0;
  const waits = [];
  const down = (cmd) => (cmd === "git" ? git : cmd === "go" ? { status: 0 } : (scans += 1, { status: 1, stderr: outage }));
  assert.equal(main({ root, run: down, out: quiet, err: quiet, env: { GOVULN_SCOPE: "workspace" }, sleep: (s) => waits.push(s) }), 1);
  assert.equal(scans, SCAN_ATTEMPTS + (mods.length - 1));
  assert.deepEqual(waits, [10, 20, 30]);
});

test("the module step loads packages from the extracted trees, not `go mod download` (the CI Go cache has no module zips)", () => {
  let args;
  assert.equal(download({ dir: GATEWAY, workOff: true }, { root, run: (c, a) => ((args = [c, ...a]), { status: 0 }), out: () => {}, err: () => {}, sleep: () => {} }), true);
  assert.deepEqual(args, ["go", "list", "-deps", "-test", "./..."]);
});
