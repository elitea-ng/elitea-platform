// Tests of the question-set check (issue 4710): each rule must refuse its case,
// and a good set must pass. A temporary git repository stands in for this one.
import { strict as assert } from "node:assert";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { describe, it } from "node:test";

import { run } from "./check.mjs";
import { gitReader, normalise, quoteProblem, sectionsOf, splitFor, TUNE_PERCENT } from "./lib.mjs";

const DOC_A = "docs/a.md";
const DOC_B = "docs/b.md";
const TEXT_A = "---\ntitle: A\n---\n\nIntro of A.\n\n## Roles\n\nAn admin can\ncreate projects.\n\n```sh\n# not a heading\n```\n\n### Details\n\nThe limit is stored per project.\n\n## Other\n\nUnrelated.\n";
const TEXT_B = "# B\n\n## Limits\n\nA project limit is set in Settings.\n";

function git(cwd, ...args) {
  return execFileSync("git", args, { cwd, encoding: "utf8", env: { ...process.env, GIT_CONFIG_GLOBAL: "/dev/null", GIT_CONFIG_SYSTEM: "/dev/null" } }).trim();
}

/** A repo with two documents, a manifest and a good set of `n` questions of each kind. */
function fixture(n = 3) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "gst-"));
  git(root, "init", "-q");
  git(root, "config", "user.email", "t@example.invalid");
  git(root, "config", "user.name", "t");
  fs.mkdirSync(path.join(root, "docs"));
  fs.writeFileSync(path.join(root, DOC_A), TEXT_A);
  fs.writeFileSync(path.join(root, DOC_B), TEXT_B);
  git(root, "add", ".");
  git(root, "commit", "-q", "-m", "docs");
  const revision = git(root, "rev-parse", "HEAD");
  const here = path.join(root, "set");
  fs.mkdirSync(path.join(here, "benchmark"), { recursive: true });
  const reader = gitReader(revision, root);
  const manifest = {
    revision,
    documents: [DOC_A, DOC_B].map((p) => ({ path: p, blob: reader.tree().get(p) })),
    benchmark: { name: "n", licence: "l", licence_url: "u", source_url: "s", file: "benchmark/p.jsonl" },
  };
  fs.writeFileSync(path.join(here, "corpus.json"), JSON.stringify(manifest));
  fs.writeFileSync(
    path.join(here, "benchmark/p.jsonl"),
    [{ id: "p1", title: "Paris", text: "Paris is in France." }, { id: "p2", title: "France", text: "France is in Europe." }].map((p) => JSON.stringify(p)).join("\n") + "\n",
  );
  const rows = [];
  const platformMulti = (i) => ({ id: `pd-multi-${i}`, kind: "multi", source: "platform-docs", form: "bridge", question: `Multi ${i}?`, answer: "a", supporting: [{ doc: DOC_A, section: "Roles", quote: "An admin can create projects." }, { doc: DOC_B, section: "Limits", quote: "A project limit is set in Settings." }] });
  for (let i = 0; i < n; i += 1) {
    rows.push(platformMulti(i));
    rows.push({ id: `pd-simple-${i}`, kind: "simple", source: "platform-docs", form: "lookup", question: `Simple ${i}?`, answer: "a", supporting: [{ doc: DOC_A, section: "Details", quote: "The limit is stored per project." }] });
  }
  rows.push({ id: "bm-multi-0", kind: "multi", source: "benchmark", form: "bridge", question: "Which continent is the country of Paris in?", answer: "Europe", supporting: [{ doc: "musique:p1", section: "Paris", quote: "Paris is in France." }, { doc: "musique:p2", section: "France", quote: "France is in Europe." }] });
  return { root, here, rows, write: (r) => fs.writeFileSync(path.join(here, "questions.jsonl"), r.map((x) => JSON.stringify({ ...x, split: x.split ?? splitFor(x.id) })).join("\n") + "\n") };
}

function check(f, rows, argv = []) {
  f.write(rows);
  return run(argv, { here: f.here, root: f.root, log: () => {}, min: 3 });
}

describe("question set check", () => {
  it("accepts a good set", () => {
    const f = fixture();
    assert.deepEqual(check(f, f.rows), []);
  });

  it("refuses a missing reference answer", () => {
    const f = fixture();
    f.rows[0].answer = "  ";
    assert.match(check(f, f.rows).join("\n"), /no reference answer/);
  });

  it("refuses a supporting document that does not exist at the revision", () => {
    const f = fixture();
    f.rows[0].supporting[1].doc = "docs/missing.md";
    assert.match(check(f, f.rows).join("\n"), /not in the corpus manifest[\s\S]*does not exist at revision/);
  });

  it("refuses a document in the manifest whose blob differs from the revision", () => {
    const f = fixture();
    const file = path.join(f.here, "corpus.json");
    const m = JSON.parse(fs.readFileSync(file, "utf8"));
    m.documents[0].blob = "0".repeat(40);
    fs.writeFileSync(file, JSON.stringify(m));
    assert.match(check(f, f.rows).join("\n"), /has blob/);
  });

  it("refuses a multi question with fewer than two documents", () => {
    const f = fixture();
    f.rows[0].supporting = [f.rows[0].supporting[0]];
    assert.match(check(f, f.rows).join("\n"), /at least two different documents/);
    f.rows[0].supporting = [f.rows[0].supporting[0], { ...f.rows[0].supporting[0] }];
    assert.match(check(f, f.rows).join("\n"), /at least two different documents/);
  });

  it("refuses a simple question without exactly one document", () => {
    const f = fixture();
    f.rows[1].supporting.push({ doc: DOC_B, section: "Limits", quote: "A project limit is set in Settings." });
    assert.match(check(f, f.rows).join("\n"), /exactly one document/);
  });

  it("refuses a quote that is not in its document", () => {
    const f = fixture();
    f.rows[0].supporting[0].quote = "An admin can delete everything.";
    assert.match(check(f, f.rows).join("\n"), /the quote is not in the document/);
  });

  it("refuses a quote that is in the document but not under the named section", () => {
    const f = fixture();
    f.rows[0].supporting[0].section = "Other";
    assert.match(check(f, f.rows).join("\n"), /not under the heading "Other"/);
    f.rows[0].supporting[0].section = "No such heading";
    assert.match(check(f, f.rows).join("\n"), /no heading named/);
  });

  it("accepts a quote under a subsection of the named section, and wrapped lines", () => {
    assert.equal(quoteProblem(TEXT_A, "Roles", "The limit is stored per project."), null);
    assert.equal(quoteProblem(TEXT_A, "Roles > Details", "The limit is stored per project."), null);
    assert.equal(quoteProblem(TEXT_A, "Roles", "An admin can create projects."), null);
    assert.equal(quoteProblem(TEXT_A, "(intro)", "title: A --- Intro of A."), null);
  });

  it("does not read a comment in a code fence as a heading", () => {
    assert.deepEqual(sectionsOf(TEXT_A).map((s) => s.title), ["(intro)", "Roles", "Details", "Other"]);
  });

  it("refuses a quote that is too short", () => {
    assert.match(quoteProblem(TEXT_A, "Roles", "admin"), /shorter than 12/);
  });

  it("refuses a duplicate id and a duplicate question", () => {
    const f = fixture();
    f.rows[2] = { ...f.rows[2], id: f.rows[0].id };
    assert.match(check(f, f.rows).join("\n"), /duplicate id/);
    const g = fixture();
    g.rows[2].question = g.rows[0].question.toUpperCase();
    assert.match(check(g, g.rows).join("\n"), /same question as/);
  });

  it("refuses a split that is not the rule's", () => {
    const f = fixture();
    f.rows[0].split = splitFor(f.rows[0].id) === "tune" ? "final" : "tune";
    assert.match(check(f, f.rows).join("\n"), /the rule gives/);
    f.rows[0].split = "dev";
    assert.match(check(f, f.rows).join("\n"), /neither tune nor final/);
  });

  it("refuses fewer than the needed questions of a kind", () => {
    const f = fixture(2);
    f.write(f.rows);
    const errors = run([], { here: f.here, root: f.root, log: () => {}, min: 4 });
    assert.match(errors.join("\n"), /multi questions; at least 4/);
    assert.match(errors.join("\n"), /simple questions; at least 4/);
  });

  it("refuses a set whose multi questions are mostly from the benchmark", () => {
    const f = fixture();
    const bm = f.rows.at(-1);
    const rows = [...f.rows.filter((r) => r.kind === "simple"), ...[0, 1, 2].map((i) => ({ ...bm, id: `bm-multi-${i}`, question: `Which continent is the country of Paris in? ${i}` }))];
    assert.match(check(f, rows).join("\n"), /most multi questions must be about the platform/);
  });

  it("refuses a benchmark quote that is not in the passage, and an unknown passage", () => {
    const f = fixture();
    f.rows.at(-1).supporting[0].quote = "Paris is in Germany, so there.";
    f.rows.at(-1).supporting[1].doc = "musique:zzz";
    const text = check(f, f.rows).join("\n");
    assert.match(text, /the quote is not in the passage/);
    assert.match(text, /not in the benchmark sample/);
  });

  it("refuses a pool that lacks a passage or names an unknown one", () => {
    const f = fixture();
    f.rows.at(-1).pool = ["musique:p1"];
    assert.match(check(f, f.rows).join("\n"), /not in the pool/);
    f.rows.at(-1).pool = ["musique:p1", "musique:p2", "musique:nope"];
    assert.match(check(f, f.rows).join("\n"), /pool passage musique:nope is not in the benchmark sample/);
    f.rows.at(-1).pool = ["musique:p1", "musique:p2"];
    assert.deepEqual(check(f, f.rows), []);
  });

  it("refuses a private path in the text", () => {
    const f = fixture();
    f.rows[0].answer = "see docs/internal/x";
    assert.match(check(f, f.rows).join("\n"), /text matches/);
  });

  it("asks for --fetch when the revision is missing", () => {
    const f = fixture();
    const file = path.join(f.here, "corpus.json");
    const m = JSON.parse(fs.readFileSync(file, "utf8"));
    m.revision = "1".repeat(40);
    fs.writeFileSync(file, JSON.stringify(m));
    f.write(f.rows);
    assert.match(run([], { here: f.here, root: f.root, log: () => {}, min: 3 }).join("\n"), /run with --fetch/);
  });

  it("checks a draft file without ids, splits or counts", () => {
    const f = fixture();
    const draft = path.join(f.here, "draft.jsonl");
    const row = { kind: "simple", source: "platform-docs", form: "lookup", question: "Q?", answer: "a", supporting: f.rows[1].supporting };
    fs.writeFileSync(draft, `${JSON.stringify(row)}\n`);
    assert.deepEqual(run(["--draft", draft], { here: f.here, root: f.root, log: () => {}, min: 3 }), []);
    fs.writeFileSync(draft, `${JSON.stringify({ ...row, answer: "" })}\n`);
    assert.match(run(["--draft", draft], { here: f.here, root: f.root, log: () => {}, min: 3 }).join("\n"), /no reference answer/);
  });

  it("writes splits by the rule", () => {
    const f = fixture();
    f.rows.forEach((r) => (r.split = "final"));
    f.write(f.rows);
    run(["--write-splits"], { here: f.here, root: f.root, log: () => {}, min: 3 });
    assert.deepEqual(run([], { here: f.here, root: f.root, log: () => {}, min: 3 }), []);
  });
});

describe("split rule", () => {
  it("is stable and gives about the tune share", () => {
    assert.equal(splitFor("pd-multi-0001"), splitFor("pd-multi-0001"));
    let tune = 0;
    for (let i = 0; i < 2000; i += 1) if (splitFor(`id-${i}`) === "tune") tune += 1;
    assert.ok(Math.abs(tune / 20 - TUNE_PERCENT) < 3, `tune share ${tune / 20}%`);
  });
  it("normalises whitespace", () => {
    assert.equal(normalise(" a \n\t b "), "a b");
  });
});
