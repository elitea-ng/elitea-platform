// Scenarios for pack-chart.mjs: what the packer removes from a chart's
// templates, and what it must leave so that the manifests keep their bytes.

import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";

import { packChart, packTemplate, parseTemplate } from "./pack-chart.mjs";
import { CASES, coverage, essence, otherFilesDiffer, referencedFiles, usedFiles } from "./check-packed-chart.mjs";

// What a template renders as, written another way than the packer reads it:
// the trim markers cut the white space next to them in the text, every
// comment renders nothing, and `{{ x }}` renders X. Only for templates built
// from text, comments and `{{ x }}` actions.
function render(src) {
  return src
    .replace(/[ \t\r\n]*\{\{-[ \t\r\n]/g, "{{ ")
    .replace(/ -\}\}[ \t\r\n]*/g, " }}")
    .replace(/\{\{ ?\/\*[\s\S]*?\*\/ ?\}\}/g, "")
    .replace(/\{\{ x \}\}/g, "X");
}

const packed = (src, opts) => packTemplate(src, "t.yaml", opts);

test("a comment with no trim markers goes, and the text around it stays", () => {
  const r = packed("a: 1\n{{/* why */}}\nb: 2\n");
  assert.equal(r.text, "a: 1\n\nb: 2\n");
  assert.equal(r.removed, 1);
  assert.equal(r.emptied, 0);
});

test("a comment with a trim marker cuts the white space that it cut before", () => {
  assert.equal(packed("a\n  {{- /* c */}}\nb").text, "a\nb");
  assert.equal(packed("a\n{{/* c */ -}}\n  b").text, "a\nb");
  assert.equal(packed("a\n  {{- /* c */ -}}\n  b").text, "ab");
});

test("a comment in the middle of a line goes with the white space its markers cut", () => {
  assert.equal(packed("key: {{- /* c */ -}} value").text, "key:value");
  assert.equal(packed("key: {{/* c */}} value").text, "key:  value");
});

test("a comment inside a string of another action is no comment", () => {
  const src = '{{ printf "{{/* not */}}" }}{{ `{{/* nor */}}` }}{{ "\\" {{/* x */}} " }}';
  assert.deepEqual(packed(src), { text: src, removed: 0, emptied: 0, bytes: 0 });
});

test("a string with }} in it does not end its action early", () => {
  const src = '{{ "}}" }}{{/* c */}}after';
  assert.equal(packed(src).text, '{{ "}}" }}after');
});

test("a comment may hold {{ and }} and its words are gone", () => {
  assert.equal(packed("x{{/* use {{ include }} here, don't */}}y").text, "xy");
});

test("a define block keeps its body and loses its comments", () => {
  const src = '{{- /* doc */ -}}\n{{- define "a.b" -}}\n{{- /* inner */ -}}\nbody\n{{- end }}\n';
  assert.equal(packed(src).text, '{{- define "a.b" -}}body\n{{- end }}\n');
});

test("a comment whose trim markers the output depends on is emptied, not left with its words", () => {
  // The newline before the comment is kept by the comment (no marker) and the
  // `{{-` after it cuts only the text after the comment: without the comment
  // `{{-` would cut both.
  const src = "{{ x }}\n{{/* long long long */}}\n{{- x }}";
  const r = packed(src);
  assert.equal(r.text, "{{ x }}\n{{/**/}}\n{{- x }}");
  assert.equal(r.emptied, 1);
  assert.equal(r.removed, 0);
  assert.equal(render(r.text), render(src));
  const both = packed("{{ x }}\n{{- /* c */ -}}\n{{/* d */}}\n{{- x }}");
  assert.equal(render(both.text), render("{{ x }}\n{{- /* c */ -}}\n{{/* d */}}\n{{- x }}"));
});

test("in a partial the text outside a define renders nowhere, so more goes", () => {
  const src = '{{/* a */}}\n{{- define "x" -}}\nbody\n{{- end }}\n\n{{/* b */}}\n{{- define "y" -}}\nbody\n{{- end }}\n';
  assert.equal(packed(src).emptied, 1);
  const p = packed(src, { partial: true });
  assert.equal(p.emptied, 0);
  assert.equal(p.removed, 2);
  assert.equal(p.text, '\n{{- define "x" -}}\nbody\n{{- end }}\n\n\n{{- define "y" -}}\nbody\n{{- end }}\n');
});

test("in a partial, the text inside a block still counts", () => {
  const src = '{{- define "x" -}}\n{{ x }}\n{{/* c */}}\n{{- x }}{{- end }}\n';
  const r = packed(src, { partial: true });
  assert.equal(r.emptied, 1);
  assert.equal(render(r.text), render(src));
});

test("random templates render the same packed as they do with their comments", () => {
  let seed = 20260101;
  const rnd = (n) => {
    seed = (seed * 1664525 + 1013904223) >>> 0;
    return seed % n;
  };
  const texts = ["", " ", "\n", "a", " b\n  ", "\n\n", "\t", "k: v\n"];
  const actions = ["{{ x }}", "{{- x }}", "{{ x -}}", "{{- x -}}", "{{/* c */}}", "{{- /* c */}}", "{{/* c */ -}}", "{{- /* c */ -}}", "{{/* c\n\nc */}}"];
  let removedTotal = 0;
  let emptiedTotal = 0;
  for (let n = 0; n < 4000; n++) {
    let src = "";
    for (let k = 1 + rnd(8); k > 0; k--) src += texts[rnd(texts.length)] + actions[rnd(actions.length)];
    src += texts[rnd(texts.length)];
    const r = packed(src);
    assert.equal(render(r.text), render(src), `template ${JSON.stringify(src)} packed as ${JSON.stringify(r.text)}`);
    // The packed text is a template too, and holds no word of a comment.
    assert.doesNotMatch(r.text, /c\n\nc|\/\* c \*\//);
    removedTotal += r.removed;
    emptiedTotal += r.emptied;
  }
  assert.ok(removedTotal > 3000, `only ${removedTotal} comments were removed: the generator tests little`);
  assert.ok(emptiedTotal > 100, `only ${emptiedTotal} comments were emptied: the generator tests little`);
});

test("a template that cannot be read is an error, never a guess", () => {
  assert.throws(() => packed("a {{/* never closed"), /t\.yaml:1: a comment is never closed/);
  assert.throws(() => packed("a\n\n{{ x "), /t\.yaml:3: an action is never closed/);
  assert.throws(() => packed('{{ "open }}'), /string in an action is never closed/);
  assert.throws(() => packed("{{/* c */ }}"), /not closed by/);
});

test("parseTemplate reads the trim markers of comments and actions", () => {
  const nodes = parseTemplate("{{- /* a */ -}}{{ x -}}{{-x}}");
  assert.deepEqual(nodes.map((n) => [n.comment, n.ltrim, n.rtrim]), [[true, true, true], [false, false, true], [false, false, false]]);
});

function sha(dir) {
  const h = createHash("sha256");
  const walk = (d) => {
    for (const e of readdirSync(d, { withFileTypes: true }).sort((a, b) => a.name.localeCompare(b.name))) {
      const p = join(d, e.name);
      if (e.isDirectory()) walk(p);
      else h.update(p.slice(dir.length)).update(readFileSync(p));
    }
  };
  walk(dir);
  return h.digest("hex");
}

function tinyChart(root) {
  const chart = join(root, "tiny");
  mkdirSync(join(chart, "templates"), { recursive: true });
  mkdirSync(join(chart, "files"));
  writeFileSync(join(chart, "Chart.yaml"), "apiVersion: v2\nname: tiny\nversion: 0.1.0\n");
  writeFileSync(join(chart, "values.yaml"), "# a values comment stays\nname: alpha\n");
  writeFileSync(join(chart, "files", "x.sh"), "{{/* not a template */}}\n");
  writeFileSync(
    join(chart, "templates", "_h.tpl"),
    '{{/* The name. */}}\n{{- define "tiny.name" -}}\n{{- /* inner */ -}}\n{{ .Values.name }}\n{{- end }}\n\n{{/* two */}}\n{{- define "tiny.two" -}}x{{- end }}\n',
  );
  writeFileSync(
    join(chart, "templates", "cm.yaml"),
    '{{- /* The map. */ -}}\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ include "tiny.name" . }}\n  # a yaml comment stays\ndata:\n  a: {{/* mid */}} "1"\n  b: {{ include "tiny.two" . }}\n',
  );
  return chart;
}

test("packChart copies the chart, packs only templates, and never touches the source", () => {
  const root = mkdtempSync(join(tmpdir(), "pack-chart-test-"));
  try {
    const chart = tinyChart(root);
    const before = sha(chart);
    const s = packChart(chart, join(root, "out"));
    assert.equal(sha(chart), before, "the source was modified");
    assert.equal(s.dest, join(root, "out", "tiny"));
    assert.ok(s.removed >= 5, `removed ${s.removed}`);
    assert.ok(s.bytesAfter < s.bytesBefore);
    assert.deepEqual(otherFilesDiffer(chart, s.dest), []);
    const cm = readFileSync(join(s.dest, "templates", "cm.yaml"), "utf8");
    assert.doesNotMatch(cm, /The map|mid/);
    assert.match(cm, /# a yaml comment stays/);
    assert.match(readFileSync(join(s.dest, "values.yaml"), "utf8"), /a values comment stays/);
    assert.match(readFileSync(join(s.dest, "files", "x.sh"), "utf8"), /not a template/);
    assert.doesNotMatch(readFileSync(join(s.dest, "templates", "_h.tpl"), "utf8"), /The name|inner|two \*/);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test("a partial that another template includes by file name is packed as a manifest", () => {
  const root = mkdtempSync(join(tmpdir(), "pack-chart-test-"));
  try {
    const chart = tinyChart(root);
    writeFileSync(join(chart, "templates", "inc.yaml"), 'x: {{ include (print $.Template.BasePath "/_h.tpl") . | quote }}\n');
    const s = packChart(chart, join(root, "out"));
    assert.match(readFileSync(join(s.dest, "templates", "_h.tpl"), "utf8"), /\{\{\/\*\*\/\}\}/, "the partial is named, so its blank lines are kept by an empty comment");
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test("a chart that holds no template, or an output inside the chart, is refused", () => {
  const root = mkdtempSync(join(tmpdir(), "pack-chart-test-"));
  try {
    const chart = tinyChart(root);
    assert.throws(() => packChart(root, join(root, "x")), /not a chart/);
    assert.throws(() => packChart(chart, join(chart, "out")), /inside the chart/);
    mkdirSync(join(root, "bare", "templates"), { recursive: true });
    writeFileSync(join(root, "bare", "Chart.yaml"), "name: bare\n");
    assert.throws(() => packChart(join(root, "bare"), join(root, "o")), /nothing to pack/);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test("helm renders the packed tiny chart as it renders the source (when helm is here)", () => {
  let helm = true;
  try {
    execFileSync("helm", ["version", "--short"], { stdio: "ignore" });
  } catch {
    helm = false;
    console.log("helm is not on PATH: the check-packed-chart.mjs run of helm-lint.yml proves this on the real chart");
  }
  if (!helm) return;
  const root = mkdtempSync(join(tmpdir(), "pack-chart-test-"));
  try {
    const chart = tinyChart(root);
    const s = packChart(chart, join(root, "out"));
    const out = (dir) => execFileSync("helm", ["template", "r", dir], { encoding: "utf8" });
    assert.equal(out(s.dest), out(chart));
    assert.match(out(chart), /name: alpha\n/);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

// check-packed-chart.mjs: the parts that need no helm.

const LINT = `
  run: helm template x deploy/helm/elitea -f deploy/helm/elitea/values-gke.yaml -f deploy/helm/tests/fixtures/network-peers.yaml
`;

test("every values file and fixture of helm-lint.yml is read out of the workflow", () => {
  assert.deepEqual(referencedFiles(LINT), ["deploy/helm/elitea/values-gke.yaml", "deploy/helm/tests/fixtures/network-peers.yaml"]);
});

test("a file that helm-lint.yml renders and no case covers is reported", () => {
  const extra = `${LINT} -f deploy/helm/elitea/values-brand-new.yaml -f deploy/helm/tests/fixtures/new-fixture.yaml`;
  assert.deepEqual(coverage(extra, CASES).uncovered, ["deploy/helm/elitea/values-brand-new.yaml", "deploy/helm/tests/fixtures/new-fixture.yaml"]);
  assert.deepEqual(coverage(LINT, CASES).uncovered, []);
});

test("the real workflow is covered by the cases, and the cases hold real files", () => {
  const wf = readFileSync(new URL("../../.github/workflows/helm-lint.yml", import.meta.url), "utf8");
  assert.ok(referencedFiles(wf).length >= 10, "read no values file out of helm-lint.yml");
  assert.deepEqual(coverage(wf, CASES).uncovered, []);
  for (const f of usedFiles(CASES)) assert.ok(readFileSync(new URL(`../../${f}`, import.meta.url)).length > 0, f);
});

test("the essence of a release is its manifest, hooks and notes", () => {
  const a = JSON.stringify({ manifest: "m", hooks: [{ path: "p", manifest: "h", weight: 1 }], info: { notes: "n", first_deployed: "t1" } });
  const b = JSON.stringify({ manifest: "m", hooks: [{ path: "p", manifest: "h", weight: 2 }], info: { notes: "n", first_deployed: "t2" } });
  assert.equal(essence(a), essence(b));
  assert.notEqual(essence(a), essence(a.replace('"n"', '"o"')));
});

test("files outside templates/ that differ are found", () => {
  const root = mkdtempSync(join(tmpdir(), "pack-chart-test-"));
  try {
    const chart = tinyChart(root);
    const s = packChart(chart, join(root, "out"));
    writeFileSync(join(s.dest, "values.yaml"), "name: other\n");
    writeFileSync(join(s.dest, "extra.txt"), "x");
    assert.deepEqual(otherFilesDiffer(chart, s.dest).sort(), ["extra.txt: only in the packed copy", "values.yaml: differs"]);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
