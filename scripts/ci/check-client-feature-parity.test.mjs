import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";

import {
  FEATURE_ROWS,
  MINIMUM_ROWS,
  SPEC_PATH,
  TABLE_PATH,
  cells,
  checkParityTable,
  checkSecuritySignalRows,
  isStatus,
  readNoticeKinds,
} from "./check-client-feature-parity.mjs";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..");

const row = (name, web = "shipped", desktop = "shipped", mobile = "shipped") => `| ${name} | ${web} | ${desktop} | ${mobile} | |`;
const doc = (rows) =>
  ["# T", "", "## Features", "", "| Feature | Web | Desktop | Mobile | Notes |", "| --- | --- | --- | --- | --- |", ...rows, "", "## After", "| not | part |"].join("\n");
const filler = (n) => Array.from({ length: n }, (_, i) => row(`Feature ${i}`));

describe("isStatus", () => {
  for (const ok of ["shipped", "planned (#12)", "n-a: no home screen"]) {
    it(`accepts ${ok}`, () => assert.ok(isStatus(ok)));
  }
  for (const bad of ["", "planned", "planned (#)", "planned (#0)", "n-a", "n-a:", "N/A", "yes", "shipped (#1)"]) {
    it(`refuses "${bad}"`, () => assert.ok(!isStatus(bad)));
  }
});

describe("cells", () => {
  it("splits on the outer and inner pipes", () => {
    assert.deepEqual(cells("| a | b |c|"), ["a", "b", "c"]);
    assert.deepEqual(cells("a | b"), ["a", "b"]);
  });

  it("keeps an escaped pipe in its cell", () => {
    assert.deepEqual(cells("| a \\| b | c |"), ["a \\| b", "c"]);
  });

  it("keeps a pipe inside a code span in its cell", () => {
    assert.deepEqual(cells("| `a|b` | ``x | `y` | z`` | c |"), ["`a|b`", "``x | `y` | z``", "c"]);
  });

  it("treats an unclosed backtick as text, so later pipes still split", () => {
    assert.deepEqual(cells("| a ` b | c |"), ["a ` b", "c"]);
  });

  it("keeps an escaped pipe at the end of the line as text", () => {
    assert.deepEqual(cells("| a | b \\|"), ["a", "b \\|"]);
  });
});

describe("checkParityTable", () => {
  it("does not count a pipe in a code span or an escaped pipe as a column", () => {
    const result = checkParityTable(
      doc([...filler(MINIMUM_ROWS), "| Pipes `a|b` | shipped | n-a: no `x|y` here | shipped | one \\| two |"]),
    );
    assert.deepEqual(result.failures, []);
  });

  it("passes a well-formed table", () => {
    const result = checkParityTable(doc(filler(MINIMUM_ROWS)));
    assert.deepEqual(result.failures, []);
    assert.equal(result.rows, MINIMUM_ROWS);
  });

  it("names a planned row without an issue and an n-a row without a reason", () => {
    const result = checkParityTable(doc([...filler(MINIMUM_ROWS), row("Fork", "shipped", "planned", "n-a")]));
    assert.equal(result.ok, false);
    assert.equal(result.failures.length, 2);
    assert.match(result.failures[0], /Desktop .*planned must name its issue/);
    assert.match(result.failures[1], /Mobile .*n-a must give a reason/);
  });

  it("fails a row with a missing platform cell", () => {
    const result = checkParityTable(doc([...filler(MINIMUM_ROWS), "| Short | shipped | shipped |"]));
    assert.equal(result.ok, false);
    assert.match(result.failures.join("\n"), /3 cells, expected 5/);
  });

  it("fails a repeated feature", () => {
    const result = checkParityTable(doc([...filler(MINIMUM_ROWS), row("Feature 0")]));
    assert.match(result.failures.join("\n"), /"Feature 0" repeats/);
  });

  it("fails a wrong header", () => {
    const text = doc(filler(MINIMUM_ROWS)).replace("| Feature | Web | Desktop | Mobile | Notes |", "| Feature | Web | Mobile | Desktop | Notes |");
    assert.match(checkParityTable(text).failures.join("\n"), /the header must be/);
  });

  it("fails an empty or missing table instead of passing it", () => {
    assert.equal(checkParityTable(doc([])).ok, false);
    assert.equal(checkParityTable("# no section").ok, false);
    assert.equal(checkParityTable("## Features\n\nprose only\n").ok, false);
  });

  it("the committed table passes", () => {
    const result = checkParityTable(fs.readFileSync(path.join(ROOT, TABLE_PATH), "utf8"));
    assert.deepEqual(result.failures, []);
  });
});

// ── ADR-0058 rows (issue 2427) ─────────────────────────────────────────────────

const KINDS = ["guardrail", "tool_denied", "rate_limited"];
const noticeRows = (kinds = KINDS) => kinds.map((kind) => row(`Blocked notice: ${kind}`));
const featureRows = (features = FEATURE_ROWS) => features.map((feature) => row(`${feature} (ADR-0058)`, "shipped", "planned (#2)", "n-a: no such surface"));
const adrDoc = ({ kinds = KINDS, features = FEATURE_ROWS, extra = [] } = {}) =>
  doc([...filler(MINIMUM_ROWS), ...noticeRows(kinds), ...featureRows(features), ...extra]);

const spec = (enumLine) =>
  [
    "components:",
    "  schemas:",
    "    Other:",
    "      properties:",
    "        kind:",
    "          type: string",
    "          enum: [not, these]",
    "    BlockedNotice:",
    "      type: object",
    "      description: >-",
    "        One typed notice.",
    "      required: [kind, reported]",
    "      properties:",
    "        kind:",
    "          type: string",
    ...(enumLine === undefined ? [] : [enumLine]),
    "          description: >-",
    "            `guardrail`: a guardrail refused.",
    "        stage:",
    "          type: string",
    "          enum: [input, output]",
    "    After:",
    "      type: object",
  ].join("\n");

describe("readNoticeKinds", () => {
  it("reads the BlockedNotice kind enum and nothing else", () => {
    assert.deepEqual(readNoticeKinds(spec("          enum: [guardrail, tool_denied, rate_limited]")), KINDS);
  });

  it("fails closed when the schema is missing", () => {
    assert.throws(() => readNoticeKinds("components:\n  schemas:\n    Other:\n      type: object\n"), /no `BlockedNotice` schema/);
  });

  it("fails closed when the kind has no enum, or an empty one", () => {
    assert.throws(() => readNoticeKinds(spec(undefined)), /has no `enum`/);
    assert.throws(() => readNoticeKinds(spec("          enum: []")), /empty enum/);
  });

  it("reads a block-style enum and a flow list over several lines", () => {
    assert.deepEqual(readNoticeKinds(spec("          enum:\n            - guardrail\n            - tool_denied # a comment\n            - 'rate_limited'")), KINDS);
    assert.deepEqual(readNoticeKinds(spec("          enum: [guardrail,\n            tool_denied, rate_limited]")), KINDS);
  });

  it("reads a spec indented by another width", () => {
    const narrow = spec("          enum: [guardrail, tool_denied, rate_limited]")
      .split("\n")
      .map((line) => line.replace(/^( +)/, (lead) => " ".repeat(lead.length / 2)))
      .join("\n");
    assert.deepEqual(readNoticeKinds(narrow), KINDS);
  });

  it("fails closed on an enum value it cannot read", () => {
    assert.throws(() => readNoticeKinds(spec("          enum: *kinds")), /cannot read/);
    assert.throws(() => readNoticeKinds(spec("          enum: [guardrail, ToolDenied]")), /not snake_case/);
  });

  it("reads the committed spec", () => {
    const kinds = readNoticeKinds(fs.readFileSync(path.join(ROOT, SPEC_PATH), "utf8"));
    assert.ok(kinds.includes("guardrail"));
    assert.ok(kinds.length >= 9, `found ${kinds.length} kinds`);
  });
});

describe("checkSecuritySignalRows", () => {
  it("passes a table with every kind shipped and every feature row", () => {
    assert.deepEqual(checkSecuritySignalRows(adrDoc(), KINDS).failures, []);
  });

  it("fails when a kind has no row", () => {
    const result = checkSecuritySignalRows(adrDoc({ kinds: ["guardrail", "rate_limited"] }), KINDS);
    assert.equal(result.ok, false);
    assert.match(result.failures.join("\n"), /no row "Blocked notice: tool_denied"/);
  });

  it("fails when a kind is planned on mobile", () => {
    const extra = [row("Blocked notice: tool_denied", "shipped", "shipped", "planned (#2426)")];
    const result = checkSecuritySignalRows(adrDoc({ kinds: ["guardrail", "rate_limited"], extra }), KINDS);
    assert.equal(result.ok, false);
    assert.deepEqual(result.failures, ['"Blocked notice: tool_denied" Mobile is "planned (#2426)": a blocked notice kind must be shipped on all three clients']);
  });

  it("fails when a kind is n-a on a client", () => {
    const extra = [row("Blocked notice: tool_denied", "shipped", "n-a: no tools", "shipped")];
    const result = checkSecuritySignalRows(adrDoc({ kinds: ["guardrail", "rate_limited"], extra }), KINDS);
    assert.match(result.failures.join("\n"), /tool_denied" Desktop is "n-a: no tools"/);
  });

  for (const missing of FEATURE_ROWS) {
    it(`fails when the feature row "${missing}" is missing`, () => {
      const result = checkSecuritySignalRows(adrDoc({ features: FEATURE_ROWS.filter((feature) => feature !== missing) }), KINDS);
      assert.equal(result.ok, false);
      assert.deepEqual(result.failures, [`no row for the ADR-0058 feature "${missing}" (a row whose name starts with it)`]);
    });
  }

  it("lets a feature row be planned (its story lands later)", () => {
    const features = FEATURE_ROWS.map((feature) => row(feature, "planned (#2384)", "planned (#2384)", "planned (#2385)"));
    const text = doc([...filler(MINIMUM_ROWS), ...noticeRows(), ...features]);
    assert.deepEqual(checkSecuritySignalRows(text, KINDS).failures, []);
  });

  it("fails an n-a feature cell with an empty reason (the shape check)", () => {
    const [first, ...rest] = FEATURE_ROWS;
    const text = adrDoc({ features: rest, extra: [row(first, "shipped", "n-a:", "n-a: ")] });
    assert.deepEqual(checkSecuritySignalRows(text, KINDS).failures, []);
    const shape = checkParityTable(text);
    assert.equal(shape.ok, false);
    assert.match(shape.failures.join("\n"), new RegExp(`"${first}" Desktop is "n-a:": n-a must give a reason`));
    assert.match(shape.failures.join("\n"), new RegExp(`"${first}" Mobile is "n-a:": n-a must give a reason`));
  });

  it("fails closed when no kind was read", () => {
    for (const kinds of [[], undefined, null]) {
      const result = checkSecuritySignalRows(adrDoc(), kinds);
      assert.equal(result.ok, false);
      assert.match(result.failures.join("\n"), /fails closed/);
    }
  });

  it("the committed table has every kind of the committed spec and every feature row", () => {
    const kinds = readNoticeKinds(fs.readFileSync(path.join(ROOT, SPEC_PATH), "utf8"));
    const result = checkSecuritySignalRows(fs.readFileSync(path.join(ROOT, TABLE_PATH), "utf8"), kinds);
    assert.deepEqual(result.failures, []);
  });
});
