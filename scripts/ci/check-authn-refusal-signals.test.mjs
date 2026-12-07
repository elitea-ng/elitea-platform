// node --test scripts/ci/check-authn-refusal-signals.test.mjs (run by no-binaries.yml)
//
// The fixtures under scripts/ci/fixtures/authn-refusal/ are synthetic Go
// files, read as text and never compiled (their imports name no real module).
// Each kind of writer has uncovered.go (a refusal with no signal) and
// signalled.go (the same file with a signal call).
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";

import { EXEMPTIONS_FILE, REASONS, REPO_ROOT, ROOTS, goFiles, lastArgument, scan } from "./check-authn-refusal-signals.mjs";
import { reaches, TIERS_FILE } from "./tier-changes.mjs";

const FIXTURES = "scripts/ci/fixtures/authn-refusal";
const fixture = (rel) => path.join(REPO_ROOT, FIXTURES, rel);
const fixtureRel = (rel) => `${FIXTURES}/${rel}`;
const run = (rel, exemptions = {}) => scan([fixture(rel)], exemptions);
const exempt = (rel, fn, reason = "upstream_status_mapping", count = 1) => ({
  exemptions: [{ file: fixtureRel(rel), function: fn, reason, count, note: "fixture" }],
});

/** The uncovered writer errors (not the exemption file's own errors). */
const writerErrors = (errors) => errors.filter((e) => e.includes("raises no security signal"));

test("an HTTP 401 writer without a signal fails, naming the file and line; with a signal call or an exemption it passes", () => {
  const { errors } = run("http/uncovered.go");
  assert.equal(writerErrors(errors).length, 1);
  assert.match(errors[0], /fixtures\/authn-refusal\/http\/uncovered\.go:9: http_401 writer in Refuse/);
  assert.deepEqual(run("http/signalled.go").errors, []);
  assert.deepEqual(run("http/uncovered.go", exempt("http/uncovered.go", "Refuse")).errors, []);
});

test("the literal 401 passed as a call argument is a writer; comparisons and cases are not", () => {
  const { errors, sites } = run("http/literal.go");
  assert.equal(sites.length, 1, JSON.stringify(sites));
  assert.match(errors[0], /http\/literal\.go:10: http_401 writer in Refuse/);
});

test("a gRPC Unauthenticated writer without a signal fails; with a signal call or an exemption it passes", () => {
  const { errors } = run("grpc/uncovered.go");
  assert.equal(writerErrors(errors).length, 1);
  assert.match(errors[0], /grpc\/uncovered\.go:17: grpc_unauthenticated writer in Server\.Get/);
  assert.deepEqual(run("grpc/signalled.go").errors, []);
  assert.deepEqual(run("grpc/uncovered.go", exempt("grpc/uncovered.go", "Server.Get", "mtls_peer_precondition")).errors, []);
});

test("the in-band AUTHENTICATION_FAILED code without a signal fails; a signal through a package helper or an exemption passes", () => {
  const { errors } = run("inband/uncovered.go");
  assert.equal(writerErrors(errors).length, 1);
  assert.match(errors[0], /inband\/uncovered\.go:16: inband_authentication_failed writer in Server\.Claim/);
  assert.deepEqual(run("inband/signalled.go").errors, []);
  assert.deepEqual(run("inband/uncovered.go", exempt("inband/uncovered.go", "Server.Claim")).errors, []);
});

test("the gateway identity refusal (403) without a signal fails, by helper call or by its text; the publish helper or an exemption passes", () => {
  const helper = run("gateway/uncovered.go");
  assert.equal(writerErrors(helper.errors).length, 1);
  assert.match(helper.errors[0], /gateway\/uncovered\.go:12: gateway_identity writer in Handler\.Serve/);
  const literal = run("gateway/literal.go");
  assert.equal(writerErrors(literal.errors).length, 1);
  assert.match(literal.errors[0], /gateway\/literal\.go:13: gateway_identity writer in Handler\.Serve/);
  assert.deepEqual(run("gateway/signalled.go").errors, []);
  assert.deepEqual(run("gateway/uncovered.go", exempt("gateway/uncovered.go", "Handler.Serve")).errors, []);
});

test("an exemption that names a function that no longer exists fails the run", () => {
  const { errors } = run("http/signalled.go", exempt("http/signalled.go", "RefuseRenamed"));
  assert.equal(errors.length, 1);
  assert.match(errors[0], /RefuseRenamed names a function that no longer exists/);
  const gone = run("http/signalled.go", exempt("http/gone.go", "Refuse"));
  assert.match(gone.errors.join("\n"), /no longer exists/);
});

test("an exemption that covers no unsignalled writer, a reason outside the closed set or a missing note fails", () => {
  assert.match(run("http/signalled.go", exempt("http/signalled.go", "Refuse")).errors.join("\n"), /covers no unsignalled writer/);
  assert.match(run("http/uncovered.go", exempt("http/uncovered.go", "Refuse", "looks_fine")).errors.join("\n"), /not one of/);
  const noNote = { exemptions: [{ file: fixtureRel("http/uncovered.go"), function: "Refuse", reason: "prompt_not_refusal", count: 1 }] };
  assert.match(run("http/uncovered.go", noNote).errors.join("\n"), /has no note/);
  assert.deepEqual([...REASONS].sort(), [
    "legacy_contract_status",
    "mtls_peer_precondition",
    "no_principal_guard",
    "prompt_not_refusal",
    "session_probe",
    "tracked_gap",
    "upstream_status_mapping",
  ]);
});

test("a tracked_gap exemption must name the open issue that adds the signal", () => {
  const entry = { file: fixtureRel("http/uncovered.go"), function: "Refuse", reason: "tracked_gap", count: 1, note: "fixture" };
  assert.match(run("http/uncovered.go", { exemptions: [entry] }).errors.join("\n"), /tracked_gap without "issue"/);
  assert.match(run("http/uncovered.go", { exemptions: [{ ...entry, issue: "#1" }] }).errors.join("\n"), /tracked_gap without "issue"/);
  assert.deepEqual(run("http/uncovered.go", { exemptions: [{ ...entry, issue: 3340 }] }).errors, []);
});

test("a no-principal guard passes only by its reviewed count per file", () => {
  const file = fixtureRel("http/guard.go");
  const { errors, sites } = run("http/guard.go");
  assert.equal(sites.filter((s) => s.status === "guard").length, 2, JSON.stringify(sites));
  assert.match(errors.join("\n"), /2 no-principal guard\(s\) found, the exemption file counts 0/);
  assert.deepEqual(run("http/guard.go", { noPrincipalGuards: { [file]: 2 } }).errors, []);
  assert.match(run("http/guard.go", { noPrincipalGuards: { [file]: 1 } }).errors.join("\n"), /counts 1/);
});

test("a writer helper makes each of its calls a writer; a stale helper entry fails", () => {
  const helpers = [{ file: fixtureRel("http/helper.go"), function: "unauthorized", note: "fixture helper" }];
  const { errors } = run("http/helper.go", { helpers });
  assert.equal(errors.length, 1, errors.join("\n"));
  assert.match(errors[0], /http\/helper\.go:14: helper unauthorized writer in Deny/);
  // A helper that signals on some calls names them: a matching call passes.
  assert.deepEqual(run("http/helper.go", { helpers: [{ ...helpers[0], signalledWhen: "^w$" }] }).errors, []);
  assert.equal(run("http/helper.go", { helpers: [{ ...helpers[0], signalledWhen: "never" }] }).errors.length, 1);
  const stale = [{ file: fixtureRel("http/helper.go"), function: "forbidden", note: "fixture helper" }];
  assert.match(run("http/helper.go", { helpers: stale }).errors.join("\n"), /helper .* names a function that does not exist/);
});

test("the real tree passes: every writer has a signal, a counted guard or a reviewed exemption", () => {
  const exemptions = JSON.parse(fs.readFileSync(EXEMPTIONS_FILE, "utf8"));
  const files = goFiles(REPO_ROOT, ROOTS);
  assert.ok(files.some((f) => f.includes("services/elitea-llm-gateway/")), "the gateway sources are scanned");
  assert.ok(files.some((f) => f.includes("services/elitea-subapp-host/")), "the sub-application host sources are scanned");
  assert.ok(!files.some((f) => f.endsWith("_test.go") || f.endsWith(".pb.go") || f.includes("/testdata/")));
  const { errors, sites } = scan(files, exemptions);
  assert.deepEqual(errors, []);
  assert.ok(sites.some((s) => s.status === "signal" && s.file.startsWith("services/elitea-llm-gateway/")));
  for (const e of exemptions.exemptions) assert.ok(REASONS.has(e.reason), `${e.file} ${e.function}`);
});

test("a change under the gateway or the sub-application host starts a job that runs the scan", () => {
  const tiers = JSON.parse(fs.readFileSync(TIERS_FILE, "utf8"));
  const workflow = (name) => fs.readFileSync(path.join(REPO_ROOT, ".github/workflows", name), "utf8");
  // ci-gateway runs for the gateway, ci-go for Main and the host; both run
  // the scan over all three services.
  assert.ok(reaches(["services/elitea-llm-gateway/internal/llmproxy/x.go"], tiers.jobs["ci-gateway"].paths));
  assert.ok(reaches(["services/elitea-subapp-host/internal/spi/x.go"], tiers.jobs["ci-go"].paths));
  assert.ok(reaches(["services/elitea-main/internal/api/x.go"], tiers.jobs["ci-go"].paths));
  for (const job of ["ci-go", "ci-gateway"]) {
    assert.ok(reaches(["scripts/ci/check-authn-refusal-signals.mjs"], tiers.jobs[job].paths), job);
    assert.ok(reaches(["scripts/ci/check-authn-refusal-signals.exemptions.json"], tiers.jobs[job].paths), job);
  }
  assert.match(workflow("ci-go.yml"), /run: node scripts\/ci\/check-authn-refusal-signals\.mjs/);
  assert.match(workflow("ci-gateway.yml"), /run: node scripts\/ci\/check-authn-refusal-signals\.mjs/);
});

test("an exemption's count must equal the writers it covers, so a writer added to an exempt function is reviewed", () => {
  assert.deepEqual(run("http/branches.go", exempt("http/branches.go", "Mixed")).errors, []);
  const wrong = run("http/branches.go", exempt("http/branches.go", "Mixed", "upstream_status_mapping", 2)).errors.join("\n");
  assert.match(wrong, /covers 1 unsignalled writer\(s\), the entry counts 2/);
  const noCount = { exemptions: [{ file: fixtureRel("http/uncovered.go"), function: "Refuse", reason: "upstream_status_mapping", note: "fixture" }] };
  assert.match(run("http/uncovered.go", noCount).errors.join("\n"), /the entry counts undefined/);
});

test("a signal in another branch does not cover a writer; a conditional signal that falls through does", () => {
  const { errors, sites } = run("http/branches.go");
  assert.equal(writerErrors(errors).length, 1, errors.join("\n"));
  assert.match(errors[0], /http\/branches\.go:19: http_401 writer in Mixed/);
  assert.equal(sites.filter((s) => s.status === "signal").length, 2);
});

test("a variable reassigned from a token check no longer holds the principal: its 401 is no guard", () => {
  const { errors, sites } = run("http/reassigned.go");
  assert.equal(sites.filter((s) => s.status === "guard").length, 0, JSON.stringify(sites));
  assert.match(errors.join("\n"), /http\/reassigned\.go:17: http_401 writer in Verify/);
});

test("a writer after a case label's colon on the same line is a writer", () => {
  const { errors } = run("http/caseclause.go.txt");
  assert.match(errors.join("\n"), /caseclause\.go\.txt:14: http_401 writer in StatusOf/);
});

test("a method is followed only through its own receiver: another type's method of the same name does not signal", () => {
  const { errors } = run("http/collision.go");
  assert.equal(writerErrors(errors).length, 1, errors.join("\n"));
  assert.match(errors[0], /http\/collision\.go:31: http_401 writer in Handler\.Serve/);
});

test("grpc/codes under another import name is still found", () => {
  assert.match(run("grpc/alias.go").errors.join("\n"), /grpc\/alias\.go:11: grpc_unauthenticated writer in Refuse/);
});

test("one call site that a helper and a writer pattern both find is one writer", () => {
  const helpers = [{ file: fixtureRel("gateway/helper.go"), function: "writeIdentityRefusal", note: "fixture helper" }];
  const { errors, sites } = run("gateway/helper.go", { helpers });
  assert.equal(sites.length, 1, JSON.stringify(sites));
  assert.equal(errors.length, 1, errors.join("\n"));
  assert.match(errors[0], /gateway\/helper\.go:12:/);
});

test("signalledWhen reads the call's last argument, past a gofmt trailing comma", () => {
  assert.equal(lastArgument("h.refuse(w, r, attempt, cause, true)"), "true");
  assert.equal(lastArgument("h.refuse(\n\tw, r,\n\tsealedAttempt{}, cause,\n\ttrue,\n)"), "true");
  assert.equal(lastArgument("h.refuse(w, f(a, true), false)"), "false");
});
