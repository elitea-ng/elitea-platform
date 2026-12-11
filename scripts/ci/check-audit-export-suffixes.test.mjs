// node --test scripts/ci/check-audit-export-suffixes.test.mjs (run by no-binaries.yml)
import assert from 'node:assert/strict';
import { test } from 'node:test';

import { check, goSuffixes, templateSuffixes } from './check-audit-export-suffixes.mjs';

const GO = `package auditexport

// multiTenantVendorSuffixes is the list.
var multiTenantVendorSuffixes = []string{
	"splunkcloud.com",
	"datadoghq.com", // the US site
}
`;
const TPL = `{{- define "x" -}}
{{- $vendorSuffixes := list "splunkcloud.com" "datadoghq.com" -}}
{{- end -}}
`;

test('reads the Go list and the template list', () => {
  assert.deepEqual(goSuffixes(GO), ['splunkcloud.com', 'datadoghq.com']);
  assert.deepEqual(templateSuffixes(TPL), ['splunkcloud.com', 'datadoghq.com']);
});

test('equal lists pass, in any order', () => {
  assert.deepEqual(check(GO, TPL), []);
  assert.deepEqual(check(GO, TPL.replace('"splunkcloud.com" "datadoghq.com"', '"datadoghq.com" "splunkcloud.com"')), []);
});

test('a suffix in one list only fails and is named', () => {
  const problems = check(GO.replace('"datadoghq.com", // the US site', '"datadoghq.com",\n\t"datadoghq.eu",'), TPL);
  assert.equal(problems.length, 1);
  assert.match(problems[0], /datadoghq\.eu refused by .*targetpolicy\.go but not by/);
  assert.match(check(GO, TPL.replace('"datadoghq.com" -}}', '"datadoghq.com" "googleapis.com" -}}'))[0], /googleapis\.com refused by .*_audit-export-targets\.tpl/);
});

test('a missing or empty list fails, never passes', () => {
  assert.equal(check('', TPL).length, 1);
  assert.equal(check(GO, '').length, 1);
  assert.equal(check('var multiTenantVendorSuffixes = []string{}', TPL).length, 1);
  assert.equal(check(GO, '{{- $vendorSuffixes := list -}}').length, 1);
  assert.equal(check(GO, TPL + TPL).length, 1, 'two template lines are ambiguous');
});

test('a duplicated suffix fails', () => {
  assert.match(check(GO.replace('"splunkcloud.com",', '"splunkcloud.com",\n\t"splunkcloud.com",'), TPL)[0], /more than once/);
});

test('a commented-out Go entry is not read', () => {
  assert.deepEqual(goSuffixes(GO.replace('"datadoghq.com", // the US site', '// "datadoghq.com",')), ['splunkcloud.com']);
});
