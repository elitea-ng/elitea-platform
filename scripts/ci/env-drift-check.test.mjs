// services/elitea-llm-gateway/scripts/env-drift-check.sh: every kind of drift fails, a warning
// too (#2575). Before, 96 warnings passed, so nobody saw a new one.

import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { after, test } from "node:test";
import { fileURLToPath } from "node:url";

const SCRIPT = fileURLToPath(new URL("../../services/elitea-llm-gateway/scripts/env-drift-check.sh", import.meta.url));
const roots = [];
after(() => roots.forEach((dir) => rmSync(dir, { recursive: true, force: true })));

/** Run the gate on a small service and chart. */
function gate({ code = "", codeTest = "", values = "env: {APP_KNOWN: ''}\n", templates = {}, allow = "", env = {} }) {
  const root = mkdtempSync(join(tmpdir(), "env-drift-"));
  roots.push(root);
  mkdirSync(join(root, "src"));
  mkdirSync(join(root, "chart/templates"), { recursive: true });
  writeFileSync(join(root, "src/main.go"), `package main\n\nvar known = os.Getenv("APP_KNOWN")\n${code}\n`);
  writeFileSync(join(root, "src/main_test.go"), `package main\n${codeTest}\n`);
  writeFileSync(join(root, "chart/values.yaml"), values);
  for (const [name, text] of Object.entries(templates)) {
    mkdirSync(dirname(join(root, "chart/templates", name)), { recursive: true });
    writeFileSync(join(root, "chart/templates", name), text);
  }
  writeFileSync(join(root, "allow.txt"), allow);
  const run = spawnSync("bash", [SCRIPT, "sample", join(root, "chart"), join(root, "allow.txt"), join(root, "src")], {
    encoding: "utf8",
    env: { ...process.env, MIN_CODE_NAMES: "1", MIN_CHART_NAMES: "1", CHART_VALUES_PREFIX: "", ...env },
  });
  return { status: run.status, out: run.stdout + run.stderr };
}

test("code and chart that agree pass", () => {
  const { status, out } = gate({});
  assert.equal(status, 0, out);
  assert.match(out, /0 fail, 0 warn/);
});

test("a new name with a default that the chart does not offer fails", () => {
  const code = 'var added = envOr("APP_ADDED", "x")';
  const { status, out } = gate({ code });
  assert.equal(status, 1, out);
  assert.match(out, /WARN: APP_ADDED is read with a default/);
  assert.equal(gate({ code, allow: "# why\nAPP_ADDED\n" }).status, 0);
});

test("a new required name that the chart does not offer fails", () => {
  const { status, out } = gate({ code: 'var added = os.Getenv("APP_ADDED")' });
  assert.equal(status, 1, out);
  assert.match(out, /FAIL: APP_ADDED/);
});

test("a name that only the chart has fails", () => {
  const values = "env: {APP_KNOWN: '', APP_DEAD: ''}\n";
  const { status, out } = gate({ values });
  assert.equal(status, 1, out);
  assert.match(out, /WARN: chart sets APP_DEAD/);
  // Not a read: a comment, and a test file.
  assert.equal(gate({ values, code: "// APP_DEAD is gone" }).status, 1);
  assert.equal(gate({ values, codeTest: 'var x = "APP_DEAD"' }).status, 1);
  // A read through a getter of its own.
  assert.equal(gate({ values, code: 'var host = get("APP_DEAD")' }).status, 0);
});

test("a name that a template adds to a map counts as set", () => {
  const code = 'var a = envOr("APP_SET_ONE", "")\nvar b = envOr("APP_SET_TWO", "")\nvar c = envOr("APP_SET_THREE", "")';
  const template = `{{- $_ := set $env "APP_SET_ONE" "1" -}}
{{- $env = merge $env (dict "APP_SET_TWO" "2") -}}
{{- $secrets = merge $secrets (dict
      "APP_SET_THREE" (dict "secretName" "s")) -}}
`;
  assert.equal(gate({ code }).status, 1);
  const { status, out } = gate({ code, templates: { "configmap.yaml": template } });
  assert.equal(status, 0, out);
});

test("a prefix, a suffix of a helper and a comment line are no names", () => {
  const { status, out } = gate({
    code: 'var p = lookup("APP_PREFIX_")\nvar s = integer("GLOBAL_BYTES")',
    templates: { "job.yaml": "{{- /*\n  RBAC: get on the named Secrets\n*/ -}}\n" },
  });
  assert.equal(status, 0, out);
});

test("a template of another program makes a name settable, not dead", () => {
  const chart = {
    code: 'var added = envOr("APP_ADDED", "x")',
    values: "main: {env: {APP_KNOWN: ''}}\n",
    templates: { "main/none.yaml": "", "job.tpl": "- name: APP_ADDED\n- name: OTHER_PROGRAM_NAME\n" },
  };
  const without = gate({ ...chart, env: { CHART_VALUES_PREFIX: "main" } });
  assert.match(without.out, /WARN: APP_ADDED/);
  const settable = gate({ ...chart, env: { CHART_VALUES_PREFIX: "main", CHART_SETTABLE_TEMPLATES: "job.tpl" } });
  assert.equal(settable.status, 0, settable.out);
  const own = gate({ ...chart, env: { CHART_VALUES_PREFIX: "main", CHART_EXTRA_TEMPLATE_DIRS: "job.tpl" } });
  assert.match(own.out, /WARN: chart sets OTHER_PROGRAM_NAME/);
  const missing = gate({ ...chart, env: { CHART_VALUES_PREFIX: "main", CHART_SETTABLE_TEMPLATES: "gone.tpl" } });
  assert.equal(missing.status, 1);
  assert.match(missing.out, /gone\.tpl, which is not a file/);
});

test("an unknown target is refused", () => {
  const run = spawnSync("bash", [SCRIPT, "elitea-mian"], { encoding: "utf8" });
  assert.equal(run.status, 2);
  assert.match(run.stderr, /usage/);
});
