// Scenarios for debian-archive-stamp.mjs: the stamp moves when Debian publishes and only then.

import assert from "node:assert/strict";
import { test } from "node:test";

import { RELEASE_URLS, declares, main, releaseDate, stamp, stampOf } from "./debian-archive-stamp.mjs";

const release = (date) => `Origin: Debian\nSuite: stable\nDate: ${date}\nValid-Until: x\n`;
const DATES = {
  [RELEASE_URLS[0]]: "Sat, 21 Nov 2026 09:15:44 UTC",
  [RELEASE_URLS[1]]: "Tue, 22 Dec 2026 14:10:14 UTC",
  [RELEASE_URLS[2]]: "Tue, 22 Dec 2026 10:04:32 UTC",
};
const serve = (dates) => async (url) => release(dates[url]);
const quiet = { log: () => {}, sleep: async () => {} };

test("a Release file's Date: is read as a timestamp", () => {
  assert.equal(releaseDate(release("Tue, 22 Dec 2026 10:04:32 UTC")), Date.UTC(2026, 11, 22, 10, 4, 32));
  assert.equal(releaseDate("Origin: Debian\n"), null);
});

test("the same archive gives the same stamp, so the layer is reused", async () => {
  const a = await stamp({ fetchText: serve(DATES), ...quiet });
  const b = await stamp({ fetchText: serve({ ...DATES }), ...quiet });
  assert.equal(a, b);
  assert.match(a, /^20261222-[0-9a-f]{12}$/);
});

test("a new publication in any one of the three suites gives a new stamp, so the layer is rebuilt", async () => {
  const before = await stamp({ fetchText: serve(DATES), ...quiet });
  for (const url of RELEASE_URLS) {
    const after = await stamp({ fetchText: serve({ ...DATES, [url]: "Wed, 23 Dec 2026 01:00:00 UTC" }), ...quiet });
    assert.notEqual(after, before, url);
  }
  // Even an hour later the same day: the stamp is not a calendar day.
  const sameDay = await stamp({ fetchText: serve({ ...DATES, [RELEASE_URLS[2]]: "Tue, 22 Dec 2026 15:00:00 UTC" }), ...quiet });
  assert.notEqual(sameDay, before);
  assert.equal(sameDay.slice(0, 8), before.slice(0, 8));
});

test("a fetch that fails once is retried; one that never answers refreshes for the day without failing the build", async () => {
  let calls = 0;
  const flaky = async (url) => {
    calls += 1;
    if (calls === 1) throw new Error("HTTP 503");
    return release(DATES[url]);
  };
  assert.equal(await stamp({ fetchText: flaky, ...quiet }), stampOf(Object.values(DATES).map((d) => Date.parse(d.replace(" UTC", " GMT")))));
  const warnings = [];
  const down = await stamp({ fetchText: async () => { throw new Error("offline"); }, now: Date.UTC(2026, 11, 22, 8), log: (l) => warnings.push(l), sleep: async () => {} });
  assert.equal(down, "unreachable-20261222");
  assert.ok(warnings.some((l) => l.startsWith("::warning::")));
});

test("--if-declared prints the stamp only for a Containerfile that declares the argument", async () => {
  const outputs = [];
  const io = { out: (s) => outputs.push(s), fetchText: serve(DATES), ...quiet };
  assert.equal(declares("FROM x\nARG DEBIAN_SECURITY_STAMP=unpinned\nRUN true\n"), true);
  assert.equal(declares("FROM x\n# ARG DEBIAN_SECURITY_STAMP\nRUN true\n"), false);
  assert.equal(await main(["--if-declared", "with"], { ...io, readFile: () => "ARG DEBIAN_SECURITY_STAMP=unpinned\n" }), 0);
  assert.match(outputs.pop(), /^20261222-[0-9a-f]{12}\n$/);
  assert.equal(await main(["--if-declared", "without"], { ...io, readFile: () => "FROM x\n" }), 0);
  assert.equal(outputs.pop(), "\n");
});

test("--value hands a stamp computed once to every build, with no fetch", async () => {
  const outputs = [];
  const io = { out: (s) => outputs.push(s), fetchText: async () => { throw new Error("must not fetch"); }, ...quiet, readFile: () => "ARG DEBIAN_SECURITY_STAMP=unpinned\n" };
  assert.equal(await main(["--if-declared", "f", "--value", "20261222-abc"], io), 0);
  assert.equal(outputs.pop(), "20261222-abc\n");
  assert.equal(await main(["--if-declared", "f", "--value", "20261222-abc"], { ...io, readFile: () => "FROM x\n" }), 0);
  assert.equal(outputs.pop(), "\n");
});
