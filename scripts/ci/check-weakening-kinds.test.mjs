// node --test scripts/ci/check-weakening-kinds.test.mjs (run by no-binaries.yml)
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';

import { PATHS, catalogEntries, check, isRegistry, kindConstants, raises } from './check-weakening-kinds.mjs';

const REPO = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');

const WEAKENING = `
const (
	// ChangeAlpha: raised below.
	ChangeAlpha = "alpha"
	ChangeBeta  = "beta"
	ChangeGamma = "gamma"
)

var weakeningCatalog = []WeakeningKind{
	{Kind: ChangeAlpha, Owner: "E0.1"},
	{Kind: ChangeBeta, Owner: "E9.9", WiredBy: "E9.9 (#1)"},
	{Kind: ChangeGamma, Owner: "E0.1"},
}
`;

const RAISER = { file: 'a.go', text: 'func f(e *E) { securityaudit.MarkControlDisabled(e, securitysignal.ChangeAlpha) }' };
const LITERAL = { file: 'b.go', text: 'func g(e *E) { securityaudit.MarkControlDisabled(e, "gamma") }' };

test('reads the constants and the catalog with its WiredBy', () => {
  assert.deepEqual(kindConstants(WEAKENING).map((c) => c.kind), ['alpha', 'beta', 'gamma']);
  const catalog = catalogEntries(WEAKENING);
  assert.equal(catalog.get('ChangeBeta'), 'E9.9 (#1)');
  assert.equal(catalog.get('ChangeAlpha'), '');
});

test('a kind with a raise site or a WiredBy passes', () => {
  assert.deepEqual(check(WEAKENING, [RAISER, LITERAL]), []);
});

test('a kind constant with no call site and no wiredBy fails the guard', () => {
  const problems = check(WEAKENING, [RAISER]);
  assert.equal(problems.length, 1);
  assert.match(problems[0], /ChangeGamma \("gamma"\) has no raise site and no WiredBy/);
});

test('a file that names the kind but raises nothing is no raise site', () => {
  const mention = { file: 'c.go', text: 'var rows = []Row{{Value: "gamma"}}' };
  assert.equal(raises(mention.text), false);
  assert.equal(check(WEAKENING, [RAISER, mention]).length, 1);
});

test('a kind mentioned only in a comment is not raised', () => {
  const comment = { file: 'd.go', text: '// MarkControlDisabled(e, "gamma")\nfunc h() {}' };
  assert.equal(check(WEAKENING, [RAISER, comment]).length, 1);
});

test('a definition of TypeControlDisabled naming the kind is no raise site', () => {
  const def = { file: 'e.go', text: 'const TypeControlDisabled = "platform.control_disabled"\nvar id = eventID("gamma", TypeControlDisabled)' };
  assert.equal(raises(def.text), false);
  assert.equal(check(WEAKENING, [RAISER, def]).length, 1);
});

test('a registry file never counts, even when it raises', () => {
  const registry = { file: 'internal/securitysignal/taxonomy_v1.go', text: 'var t = Type{Type: TypeControlDisabled, Values: []string{"gamma"}}' };
  assert.equal(isRegistry(registry.file), true);
  assert.equal(check(WEAKENING, [RAISER, registry]).length, 1);
});

test('a signal literal of the type is a raise site', () => {
  assert.equal(raises('return Input{Type: securitysignal.TypeControlDisabled}'), true);
});

test('a constant missing from the catalog fails', () => {
  const text = WEAKENING.replace('ChangeGamma = "gamma"', 'ChangeGamma = "gamma"\n\tChangeDelta = "delta"');
  assert.match(check(text, [RAISER, LITERAL]).join('\n'), /ChangeDelta \("delta"\) is not in the catalog/);
});

test('the real weakening.go passes against the repository', async () => {
  const { execFileSync } = await import('node:child_process');
  const out = execFileSync(process.execPath, [path.join(REPO, 'scripts/ci/check-weakening-kinds.mjs')], { encoding: 'utf8' });
  assert.match(out, /every detection-weakening kind is raised or owned/);
  assert.ok(fs.existsSync(path.join(REPO, PATHS.weakening)));
});
