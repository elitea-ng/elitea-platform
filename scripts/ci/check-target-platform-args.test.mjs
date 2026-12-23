import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { check, platformArgs } from "./check-target-platform-args.mjs";

test("a default is a problem, a bare declaration is not", () => {
  const bad = platformArgs("FROM golang AS b\nARG TARGETOS=linux\nARG TARGETARCH=amd64\n");
  assert.equal(bad.count, 2);
  assert.match(bad.problems[1], /line 3: ARG TARGETARCH has a default/);
  assert.deepEqual(platformArgs("FROM golang AS b\nARG TARGETOS\nARG TARGETARCH\n"), { count: 2, problems: [] });
});

test("several arguments, continued lines, comments and other names", () => {
  assert.equal(platformArgs("ARG TARGETOS TARGETARCH=arm64").problems.length, 1);
  assert.match(platformArgs("RUN a \\\n  b\nARG TARGETARCH=").problems[0], /line 3/);
  assert.match(platformArgs("ARG VERSION=1 \\\n  BUILDPLATFORM=linux/amd64").problems[0], /BUILDPLATFORM/);
  assert.deepEqual(platformArgs("# ARG TARGETARCH=amd64\nARG VERSION=dev\nARG MY_TARGETARCH=x"), { count: 0, problems: [] });
});

test("this repository is clean, and the check reads it", () => {
  const { count, problems } = check(path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../.."));
  assert.deepEqual(problems, []);
  assert.ok(count >= 10, `read only ${count} platform arguments`);
});
