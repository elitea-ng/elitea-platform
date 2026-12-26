// Scenarios for go-test-shards.mjs. The split must put each package in exactly
// one shard, so the error shapes are held here. The real workspace is checked
// last, with the real shard file.

import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";

import {
  assign,
  defaultShardFile,
  joinProfiles,
  listWorkspacePackages,
  mergeCoverage,
  parsePattern,
  parseShards,
  parseTestList,
  partition,
  runExpression,
  specificity,
  testFilter,
} from "./go-test-shards.mjs";

const pkg = (dir, module = "svc") => ({ module, dir, importPath: `example.com/${dir}` });
const shard = (name, packages, storage = false) => ({ name, storage, packages });

test("an exact pattern beats a /... pattern on the same path, and a longer path beats a shorter one", () => {
  assert.equal(specificity("svc/api", "svc/api/v2"), -1);
  assert.ok(specificity("svc/api", "svc/api") > specificity("svc/api/...", "svc/api"));
  assert.ok(specificity("svc/api/v2/...", "svc/api/v2/x") > specificity("svc/api/...", "svc/api/v2/x"));
  assert.ok(specificity("svc/api/...", "svc/api/v2/x") > specificity("...", "svc/api/v2/x"));
  assert.equal(specificity("svc/api/...", "svc/apix"), -1);
  assert.equal(specificity("...", "anything/at/all"), 0);
});

test("the most specific shard gets the package", () => {
  const shards = [shard("core", ["svc/api/eliteacore"]), shard("api", ["svc/api/..."]), shard("rest", ["..."])];
  const { byShard, errors } = assign(shards, [pkg("svc/api"), pkg("svc/api/eliteacore"), pkg("svc/api/mcp"), pkg("libs/x")]);
  assert.deepEqual(errors, []);
  assert.deepEqual(byShard.get("core").map((p) => p.dir), ["svc/api/eliteacore"]);
  assert.deepEqual(byShard.get("api").map((p) => p.dir), ["svc/api", "svc/api/mcp"]);
  assert.deepEqual(byShard.get("rest").map((p) => p.dir), ["libs/x"]);
});

test("a package in no shard is an error", () => {
  const { errors } = assign([shard("api", ["svc/api/..."])], [pkg("svc/api"), pkg("libs/x")]);
  assert.deepEqual(errors, ["package libs/x is in no shard"]);
});

test("a package that two shards claim with the same specificity is an error", () => {
  const { errors } = assign([shard("a", ["svc/..."]), shard("b", ["svc/..."]), shard("rest", ["..."])], [pkg("svc/x")]);
  assert.ok(errors.includes("package svc/x is in 2 shards (a, b) with the same specificity"), errors.join("\n"));
});

test("two catch-all shards are an error", () => {
  const { errors } = assign([shard("a", ["..."]), shard("b", ["..."])], [pkg("svc/x")]);
  assert.ok(errors.some((error) => error.startsWith("package svc/x is in 2 shards")), errors.join("\n"));
});

test("a stale pattern and an empty shard are errors", () => {
  const { errors } = assign([shard("gone", ["svc/removed/..."]), shard("rest", ["..."])], [pkg("svc/x")]);
  assert.ok(errors.includes("shard gone: pattern svc/removed/... selects no package (stale)"), errors.join("\n"));
  assert.ok(errors.includes("shard gone selects no package"), errors.join("\n"));
});

test("a pattern that another shard always beats is stale", () => {
  const { errors } = assign([shard("a", ["svc/x"]), shard("b", ["svc/x/..."]), shard("rest", ["..."])], [pkg("svc/x"), pkg("libs/y")]);
  assert.ok(errors.includes("shard b: pattern svc/x/... selects no package (stale)"), errors.join("\n"));
});

test("an empty package list is an error", () => {
  const { errors } = assign([shard("rest", ["..."])], []);
  assert.deepEqual(errors, ["the workspace lists no package; an empty split cannot pass"]);
});

test("the shard file rejects bad shapes", () => {
  const good = { shards: [{ name: "rest", storage: false, packages: ["..."] }] };
  assert.equal(parseShards(JSON.stringify(good)).length, 1);
  const bad = [
    "not json",
    JSON.stringify({ shards: [] }),
    JSON.stringify({ shards: [{ name: "Bad Name", storage: false, packages: ["..."] }] }),
    JSON.stringify({ shards: [{ name: "a", storage: false, packages: ["..."] }, { name: "a", storage: false, packages: ["x"] }] }),
    JSON.stringify({ shards: [{ name: "a", storage: "yes", packages: ["..."] }] }),
    JSON.stringify({ shards: [{ name: "a", storage: false, packages: [] }] }),
    JSON.stringify({ shards: [{ name: "a", storage: false, packages: ["/abs"] }] }),
    JSON.stringify({ shards: [{ name: "a", storage: false, packages: ["svc/../x"] }] }),
    JSON.stringify({ shards: [{ name: "a", storage: false, packages: ["svc/.../x"] }] }),
    JSON.stringify({ shards: [{ name: "a", storage: false, packages: ["svc/"] }] }),
  ];
  for (const text of bad) {
    assert.throws(() => parseShards(text), undefined, text);
  }
});

test("the package list comes from go list -m and go list -find", () => {
  const root = path.join(os.tmpdir(), "root");
  const calls = [];
  const run = (cmd, args, options) => {
    calls.push([cmd, args.join(" "), options.cwd]);
    if (args[1] === "-m") {
      return `${root}/svc\n${root}/libs/x\n`;
    }
    if (options.cwd === `${root}/svc`) {
      return `example.com/svc\t${root}/svc\nexample.com/svc/api\t${root}/svc/api\n`;
    }
    return `example.com/x\t${root}/libs/x\n`;
  };
  const { modules, packages } = listWorkspacePackages(root, run);
  assert.deepEqual(modules, ["svc", "libs/x"]);
  assert.deepEqual(packages.map((p) => `${p.module} ${p.dir} ${p.importPath}`), [
    "svc svc example.com/svc",
    "svc svc/api example.com/svc/api",
    "libs/x libs/x example.com/x",
  ]);
  assert.ok(calls.slice(1).every(([, args]) => args.includes("-find")), "the package list must not resolve imports");
});

test("an empty module list is an error", () => {
  assert.throws(() => listWorkspacePackages("/r", () => "\n"), /no workspace module/);
});

test("coverage profiles of one module join under one mode line", () => {
  assert.equal(joinProfiles(["mode: atomic\na.go:1.1,2.2 1 1\n", "mode: atomic\nb.go:1.1,2.2 1 0\n"]), "mode: atomic\na.go:1.1,2.2 1 1\nb.go:1.1,2.2 1 0\n");
  assert.throws(() => joinProfiles(["mode: atomic\n", "mode: set\n"]), /different modes/);
  assert.throws(() => joinProfiles(["a.go:1.1,2.2 1 1\n"]), /must start with/);
  assert.throws(() => joinProfiles([""]), /no coverage profile/);
});

test("the merge joins the same module across shards and keeps the others", () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "go-shards-"));
  try {
    const write = (rel, text) => {
      fs.mkdirSync(path.dirname(path.join(dir, rel)), { recursive: true });
      fs.writeFileSync(path.join(dir, rel), text);
    };
    write("in/coverage-go-a/services/main/coverage.out", "mode: atomic\na.go:1.1,2.2 1 1\n");
    write("in/coverage-go-b/services/main/coverage.out", "mode: atomic\nb.go:1.1,2.2 1 1\n");
    write("in/coverage-go-b/libs/x/coverage.out", "mode: atomic\nx.go:1.1,2.2 1 1\n");
    const merged = mergeCoverage(path.join(dir, "in"), path.join(dir, "out"));
    assert.deepEqual(merged, ["libs/x/coverage.out", "services/main/coverage.out"]);
    assert.equal(fs.readFileSync(path.join(dir, "out/services/main/coverage.out"), "utf8"), "mode: atomic\na.go:1.1,2.2 1 1\nb.go:1.1,2.2 1 1\n");
    fs.mkdirSync(path.join(dir, "empty/coverage-go-a"), { recursive: true });
    assert.throws(() => mergeCoverage(path.join(dir, "empty"), path.join(dir, "out2")), /no coverage.out/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("the repository's shard file puts every workspace package in exactly one shard", () => {
  const shards = parseShards(fs.readFileSync(defaultShardFile, "utf8"));
  const { packages } = listWorkspacePackages();
  const { byShard, errors } = assign(shards, packages);
  assert.deepEqual(errors, []);
  // A split package is in several shards, each with its own part.
  const all = [...byShard.values()].flat();
  assert.equal(new Set(all.map((p) => p.importPath)).size, packages.length);
  for (const [importPath, parts] of Map.groupBy(all.filter((p) => p.part), (p) => p.importPath)) {
    assert.deepEqual(parts.map((p) => p.part.index).sort(), Array.from({ length: parts[0].part.count }, (_, i) => i + 1), importPath);
  }
  assert.equal(all.filter((p) => !p.part).length + new Set(all.filter((p) => p.part).map((p) => p.importPath)).size, packages.length);
});

test("a pattern may end in a part, and a bad part is an error", () => {
  assert.deepEqual(parsePattern("svc/db/repos#2/3"), { base: "svc/db/repos", part: { index: 2, count: 3 } });
  assert.deepEqual(parsePattern("svc/db"), { base: "svc/db", part: null });
  for (const bad of ["svc/x#0/2", "svc/x#3/2", "svc/x#1/1", "svc/x#1/99", "svc/x#a/2", "svc/x#1", "svc/x#1/2/3"]) {
    assert.throws(() => parsePattern(bad), /bad part/, bad);
  }
  // A part scores like the exact path, so it beats a /... pattern on the same path.
  assert.equal(specificity("svc/api#1/2", "svc/api"), specificity("svc/api", "svc/api"));
  assert.equal(specificity("svc/api#1/2", "svc/api/v2"), -1);
  const file = (packages) => JSON.stringify({ shards: [{ name: "a", storage: false, packages }] });
  assert.throws(() => parseShards(file(["svc/api/...#1/2"])), /one package/);
  assert.throws(() => parseShards(file(["...#1/2"])), /one package/);
  assert.throws(() => parseShards(file(["svc/api#5/2"])), /bad part/);
  assert.equal(parseShards(file(["svc/api#1/2"]))[0].packages[0], "svc/api#1/2");
});

test("the parts of a package go to different shards, and every part must be there", () => {
  const rest = shard("rest", ["..."]);
  const two = [shard("a", ["svc/db/repos#1/2", "svc/db/..."]), shard("b", ["svc/db/repos#2/2"]), rest];
  const ok = assign(two, [pkg("svc/db"), pkg("svc/db/repos"), pkg("libs/x")]);
  assert.deepEqual(ok.errors, []);
  assert.deepEqual(ok.byShard.get("a").map((p) => [p.dir, p.part?.index]), [["svc/db", undefined], ["svc/db/repos", 1]]);
  assert.deepEqual(ok.byShard.get("b").map((p) => [p.dir, p.part?.index, p.part?.count]), [["svc/db/repos", 2, 2]]);

  const errorsOf = (shards) => assign(shards, [pkg("svc/db/repos"), pkg("libs/x")]).errors.join("\n");
  assert.match(errorsOf([shard("a", ["svc/db/repos#1/2"]), rest]), /part 2\/2 is in no shard/);
  assert.match(errorsOf([shard("a", ["svc/db/repos#1/3"]), shard("b", ["svc/db/repos#3/3"]), rest]), /part 2\/3 is in no shard/);
  assert.match(errorsOf([shard("a", ["svc/db/repos#1/2"]), shard("b", ["svc/db/repos#1/2"]), rest]), /part 1\/2 is claimed two times \(a, b\)/);
  assert.match(errorsOf([shard("a", ["svc/db/repos#1/2"]), shard("b", ["svc/db/repos#2/3"]), rest]), /disagree on the count/);
  assert.match(errorsOf([shard("a", ["svc/db/repos#1/2", "svc/db/repos#2/2"]), rest]), /same shard/);
  assert.match(errorsOf([shard("a", ["svc/db/repos#1/2"]), shard("b", ["svc/db/repos"]), rest]), /whole package and another claims a part/);
  // A shard that names a part of a package that is not in the workspace is stale.
  const stale = assign([shard("a", ["svc/gone#1/2"]), shard("b", ["svc/gone#2/2"]), rest], [pkg("libs/x")]).errors.join("\n");
  assert.match(stale, /svc\/gone#1\/2 selects no package \(stale\)/);
});

test("the tests of a package are partitioned: no test lost, none twice, the halves equal in size", () => {
  const names = Array.from({ length: 101 }, (_, i) => `Test${String((i * 37) % 101).padStart(3, "0")}`);
  for (const count of [2, 3, 8]) {
    const parts = partition(names, count);
    assert.equal(parts.length, count);
    assert.deepEqual(parts.flat().sort(), [...names].sort());
    assert.equal(new Set(parts.flat()).size, names.length);
    assert.ok(Math.max(...parts.map((p) => p.length)) - Math.min(...parts.map((p) => p.length)) <= 1);
  }
  // The input order does not matter: every shard gets the same partition.
  assert.deepEqual(partition([...names].reverse(), 2), partition(names, 2));
  // A test added later moves only the names after it, and never loses one.
  assert.deepEqual(partition(["TestA", "TestB", "TestC"], 2), [["TestA", "TestC"], ["TestB"]]);
  assert.throws(() => partition(["TestA"], 2), /fewer than its 2 parts/);
  assert.throws(() => partition(["TestA", "TestB"], 1), /2 or more parts/);
});

test("the test list of go test is read, benchmarks are dropped, and an unknown name is an error", () => {
  const out = "TestB\nTestA\nExampleThing\nFuzzParse\nBenchmarkSlow\nTest\u00e9t\u00e9\nok  \tgithub.com/x/y\t0.618s\n";
  assert.deepEqual(parseTestList(out), ["ExampleThing", "FuzzParse", "TestA", "TestB", "Test\u00e9t\u00e9"].sort());
  assert.deepEqual(parseTestList("?   \tpkg\t[no test files]\n"), []);
  assert.throws(() => parseTestList("TestA\nTestA\n"), /two times/);
  assert.throws(() => parseTestList("TestA\nSetupThing\n"), /not a Test, Example, Fuzz or Benchmark/);
  assert.throws(() => parseTestList("TestA\n--- FAIL: oops\n"), /cannot read/);
});

test("the -run expression selects the names of its part, and only those, with their subtests", () => {
  const names = ["TestFoo", "TestFooBar", "TestFoo_Baz", "ExampleFoo", "FuzzFoo", "TestA$B"];
  const mine = names.slice(0, 3);
  const expression = runExpression(mine);
  assert.equal(expression, "^(?:TestFoo|TestFooBar|TestFoo_Baz)$");
  // go test -run splits at "/" and anchors per level: the first level is this expression.
  const first = new RegExp(expression);
  assert.deepEqual(names.filter((name) => first.test(name)), mine);
  assert.equal(runExpression(["TestA$B.c"]), "^(?:TestA\\$B\\.c)$");
  assert.ok(!expression.includes("/"));
});

test("test-filter proves the expression: it lists the tests twice and compares", () => {
  const names = ["TestA", "TestB", "TestC", "TestD", "BenchmarkX"];
  const calls = [];
  const honest = (command, args) => {
    calls.push(args);
    const expression = args[2];
    const regexp = new RegExp(expression);
    return names.filter((name) => regexp.test(name)).join("\n") + "\nok  \tpkg\t0.1s\n";
  };
  assert.equal(testFilter({ importPath: "pkg", index: 1, count: 2, race: true }, honest), "^(?:TestA|TestC)$");
  assert.equal(testFilter({ importPath: "pkg", index: 2, count: 2 }, honest), "^(?:TestB|TestD)$");
  assert.deepEqual(calls[0], ["test", "-list", ".", "-race", "pkg"]);
  assert.deepEqual(calls[1], ["test", "-list", "^(?:TestA|TestC)$", "-race", "pkg"]);
  // A binary that answers the second list with one more test: the part is refused.
  const greedy = (command, args) => (args[2] === "." ? honest(command, args) : "TestA\nTestB\nTestC\n");
  assert.throws(() => testFilter({ importPath: "pkg", index: 1, count: 2 }, greedy), /selects 3 test\(s\), not the 2/);
  // An expression over the limit asks for more parts.
  const many = Array.from({ length: 6000 }, (_, i) => `Test${"x".repeat(40)}${i}`).join("\n");
  assert.throws(() => testFilter({ importPath: "pkg", index: 1, count: 2 }, () => many), /use more parts/);
});

test("coverage blocks that two profiles hold are written once, with the counts added", () => {
  const a = "mode: atomic\nf.go:1.1,2.2 2 3\ng.go:1.1,2.2 1 0\n";
  const b = "mode: atomic\nf.go:1.1,2.2 2 4\ng.go:1.1,2.2 1 1\nh.go:5.1,6.2 1 1\n";
  assert.equal(joinProfiles([a, b]), "mode: atomic\nf.go:1.1,2.2 2 7\ng.go:1.1,2.2 1 1\nh.go:5.1,6.2 1 1\n");
  assert.equal(joinProfiles(["mode: set\nf.go:1.1,2.2 2 1\n", "mode: set\nf.go:1.1,2.2 2 0\n"]), "mode: set\nf.go:1.1,2.2 2 1\n");
  assert.throws(() => joinProfiles([a, "mode: atomic\nf.go:1.1,2.2 9 1\n"]), /2 and 9 statements/);
  assert.throws(() => joinProfiles(["mode: atomic\nnot a block\n"]), /cannot read/);
});
