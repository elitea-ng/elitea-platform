// Scenarios for apt-install.mjs: a slow or failing mirror hands over to the next one.

import assert from "node:assert/strict";
import { test } from "node:test";

import { DOWNLOAD_TIMEOUT_MS, INSTALL_TIMEOUT_MS, UPDATE_TIMEOUT_MS, currentMirror, installWithFailover, plan, rewriteMirror } from "./apt-install.mjs";

const DEB822 = `Types: deb
URIs: http://azure.archive.ubuntu.com/ubuntu/
Suites: resolute resolute-updates
Components: main universe

Types: deb
URIs: http://security.ubuntu.com/ubuntu
Suites: resolute-security
Components: main
`;

function fakeFs(files) {
  const store = new Map(Object.entries(files));
  return {
    store,
    existsSync: (p) => p === "/etc/apt/sources.list.d" || store.has(p),
    readdirSync: () => [...store.keys()].filter((k) => k.startsWith("/etc/apt/sources.list.d/")).map((k) => k.split("/").pop()),
    readFileSync: (p) => store.get(p),
    writeFileSync: (p, t) => store.set(p, t),
  };
}

/** A runner whose commands answer by `behave(argv, mirrorInSources)`; records what ran. */
function harness(behave, sources = DEB822) {
  const fsApi = fakeFs({ "/etc/apt/sources.list.d/ubuntu.sources": sources });
  const calls = [];
  const logs = [];
  const run = (argv, timeoutMs) => {
    const mirror = currentMirror(fsApi.store.get("/etc/apt/sources.list.d/ubuntu.sources"));
    calls.push({ cmd: argv.slice(0, 3).join(" "), timeoutMs, mirror });
    return behave(argv, mirror) ?? { status: 0, timedOut: false };
  };
  return { fsApi, calls, logs, io: { run, fs: fsApi, log: (l) => logs.push(l), arch: "amd64" } };
}

test("the mirror of the sources is read, and only the Ubuntu archive URIs are rewritten", () => {
  assert.equal(currentMirror(DEB822), "http://azure.archive.ubuntu.com/ubuntu");
  const out = rewriteMirror(DEB822, "http://archive.ubuntu.com/ubuntu");
  assert.match(out, /URIs: http:\/\/archive\.ubuntu\.com\/ubuntu\/\n/);
  assert.match(out, /URIs: http:\/\/security\.ubuntu\.com\/ubuntu\n/, "security.ubuntu.com has no peer and stays");
  assert.equal(rewriteMirror("deb http://us.archive.ubuntu.com/ubuntu/ resolute main", "http://mirrors.edge.kernel.org/ubuntu"), "deb http://mirrors.edge.kernel.org/ubuntu/ resolute main");
});

test("a healthy mirror: update, download, install, once, on the configured mirror", () => {
  const h = harness(() => undefined);
  assert.equal(installWithFailover(h.io, ["xvfb", "pkg-config"]), 0);
  assert.deepEqual(h.calls.map((c) => c.cmd), ["apt-get update -q", "apt-get install -y", "apt-get install -y"]);
  assert.deepEqual(h.calls.map((c) => c.timeoutMs), [UPDATE_TIMEOUT_MS, DOWNLOAD_TIMEOUT_MS, INSTALL_TIMEOUT_MS]);
  assert.ok(h.calls.every((c) => c.mirror === "http://azure.archive.ubuntu.com/ubuntu"));
  assert.equal(h.fsApi.store.get("/etc/apt/sources.list.d/ubuntu.sources"), DEB822, "sources untouched");
});

test("2026-12-22: a download that runs into its bound moves on to the next mirror and the job goes on", () => {
  // azure.archive.ubuntu.com served 64.7 MB at 22.7 kB/s: the download never ends inside its bound.
  const h = harness((argv, mirror) => (argv.includes("--download-only") && mirror.includes("azure") ? { status: null, timedOut: true } : undefined));
  assert.equal(installWithFailover(h.io, ["libgtk-3-dev"]), 0);
  const download = h.calls.filter((c) => c.cmd === "apt-get install -y");
  assert.deepEqual(download.map((c) => c.mirror), ["http://azure.archive.ubuntu.com/ubuntu", "http://archive.ubuntu.com/ubuntu", "http://archive.ubuntu.com/ubuntu"]);
  assert.match(h.logs.join("\n"), /download took more than 240 s on the configured mirror; trying the next mirror/);
  assert.match(h.fsApi.store.get("/etc/apt/sources.list.d/ubuntu.sources"), /archive\.ubuntu\.com\/ubuntu\/\n/, "the working mirror stays for the job's later apt steps");
});

test("a slow update fails over too, and every mirror failing fails the step with the last reason", () => {
  const h = harness(() => ({ status: null, timedOut: true }));
  assert.equal(installWithFailover(h.io, ["x"]), 1);
  assert.equal(h.fsApi.store.get("/etc/apt/sources.list.d/ubuntu.sources"), DEB822, "a failed run leaves the sources as it found them");
  assert.equal(h.calls.length, plan({ sourcesText: DEB822, arch: "amd64" }).length, "one bounded update per mirror, no download after a timed-out update");
  assert.match(h.logs.at(-1), /^::error::apt-install: no mirror delivered the packages \(last: update took more than 180 s on http:\/\/mirrors\.edge\.kernel\.org/);
});

test("a failure of the install after the download is not retried on another mirror", () => {
  const h = harness((argv) => (!argv.includes("--download-only") && argv[0] === "apt-get" && argv[1] === "install" ? { status: 100, timedOut: false } : undefined));
  assert.equal(installWithFailover(h.io, ["x"]), 100);
  assert.equal(h.calls.filter((c) => c.cmd === "apt-get update -q").length, 1);
});

test("no Ubuntu archive in the sources (Debian image) and a non-amd64 host: the sources as they are, twice, never rewritten", () => {
  const debian = "Types: deb\nURIs: http://deb.debian.org/debian\nSuites: trixie\n";
  assert.deepEqual(plan({ sourcesText: debian, arch: "amd64" }), [null, null]);
  assert.deepEqual(plan({ sourcesText: DEB822, arch: "arm64" }), [null, null]);
  const h = harness(() => ({ status: 100, timedOut: false }), debian);
  assert.equal(installWithFailover(h.io, ["x"]), 1);
  assert.equal(h.fsApi.store.get("/etc/apt/sources.list.d/ubuntu.sources"), debian);
});

test("a call with no package is refused", () => {
  const h = harness(() => undefined);
  assert.equal(installWithFailover(h.io, []), 2);
  assert.equal(h.calls.length, 0);
});

test("a mirror switch changes only the Ubuntu archive URIs: signatures, other sources and options stay", () => {
  const text = `Types: deb
URIs: http://azure.archive.ubuntu.com/ubuntu/
Suites: resolute
Components: main
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg

Types: deb
URIs: https://packages.microsoft.com/ubuntu/26.04/prod
Suites: resolute
Components: main
Signed-By: /usr/share/keyrings/microsoft-prod.gpg

deb [signed-by=/etc/apt/keyrings/x.gpg] https://deb.debian.org/debian trixie main
deb [arch=amd64 signed-by=/usr/share/keyrings/ubuntu-archive-keyring.gpg] http://security.ubuntu.com/ubuntu resolute-security main
`;
  const out = rewriteMirror(text, "http://archive.ubuntu.com/ubuntu");
  const changed = out.split("\n").filter((l, i) => l !== text.split("\n")[i]);
  assert.deepEqual(changed, ["URIs: http://archive.ubuntu.com/ubuntu/"], "one line changes");
  assert.equal(out.match(/Signed-By|signed-by/g).length, 4, "no Signed-By is dropped, and none is added or [trusted=yes]");
  assert.doesNotMatch(out, /trusted|allow-insecure|AllowUnauthenticated/i);
});
