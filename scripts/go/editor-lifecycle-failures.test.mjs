import assert from "node:assert/strict";
import test from "node:test";
import { failureReport, MAX_LINES_PER_TEST } from "./editor-lifecycle-failures.mjs";

const line = (event) => JSON.stringify(event);

test("a failed test is printed with the output it wrote", () => {
  const log = [
    line({ Action: "output", Package: "p", Test: "TestA", Output: "    x_test.go:1: boom\n" }),
    line({ Action: "output", Package: "p", Test: "TestB", Output: "fine\n" }),
    line({ Action: "pass", Package: "p", Test: "TestB" }),
    line({ Action: "fail", Package: "p", Test: "TestA" }),
  ].join("\n");
  const report = failureReport(log);
  assert.deepEqual(report, ["--- failed tests ---", "FAIL p TestA", "        x_test.go:1: boom"]);
});

test("a failed package without a failed test shows its own output, and loose lines show too", () => {
  const log = [
    line({ Action: "output", Package: "p", Output: "panic: no\n" }),
    line({ Action: "fail", Package: "p" }),
    "# p [build failed]",
  ].join("\n");
  const report = failureReport(log);
  assert.ok(report.includes("FAIL package p"));
  assert.ok(report.includes("    panic: no"));
  assert.ok(report.includes("    # p [build failed]"));
});

test("a log with no failure says so", () => {
  assert.match(failureReport(line({ Action: "pass", Package: "p" }))[0], /no failed test/);
});

test("only the last lines of one test are kept", () => {
  const events = [];
  for (let i = 0; i < MAX_LINES_PER_TEST + 10; i++) {
    events.push(line({ Action: "output", Package: "p", Test: "T", Output: `line ${i}\n` }));
  }
  events.push(line({ Action: "fail", Package: "p", Test: "T" }));
  const report = failureReport(events.join("\n"));
  assert.equal(report.length, 2 + MAX_LINES_PER_TEST);
  assert.equal(report.at(-1), `    line ${MAX_LINES_PER_TEST + 9}`);
});
