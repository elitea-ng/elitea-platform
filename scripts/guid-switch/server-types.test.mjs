import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import test from 'node:test';
import { SPEC_PATH, loadRules } from './contract-2.mjs';
import { annotate, goTypeOf } from './server-types.mjs';

const YAML = createRequire(new URL('../ci/package.json', import.meta.url))('yaml');

const SPEC = `openapi: "3.0.3"
info: { title: t, version: "2.0.0" }
paths:
  /projects/{project_id}/skills/{skill_id}:
    get:
      parameters:
        - { name: project_id, in: path, required: true, schema: { type: string, format: uuid } }
        - { name: skill_id, in: path, required: true, schema: { type: string, format: uuid } }
        - { name: toolkit_ids, in: query, required: false, schema: { type: array, items: { type: string, format: uuid } } }
        - { name: execution_id, in: query, required: false, schema: { type: string, format: uuid } }
components:
  schemas:
    Thing:
      type: object
      properties:
        project_id: { type: string, format: uuid }
        application_version_id: { type: string, format: uuid }
        skill_version_id: { type: string, format: uuid }
        user_id: { type: integer }
`;

const typed = (document) => {
  const out = new Map();
  const { done } = annotate(document, loadRules());
  for (const entry of done) out.set(entry.pointer, entry.type);
  return out;
};

test('a path or query id is a Ref, a property is the id itself, a list of ids is a list', () => {
  const document = YAML.parseDocument(SPEC);
  const types = typed(document);
  assert.equal(types.get('#/paths/~1projects~1{project_id}~1skills~1{skill_id}/get/parameters/0/schema'), 'objectids.Ref[objectids.ProjectID]');
  assert.equal(types.get('#/paths/~1projects~1{project_id}~1skills~1{skill_id}/get/parameters/1/schema'), 'objectids.Ref[objectids.SkillID]');
  assert.equal(types.get('#/paths/~1projects~1{project_id}~1skills~1{skill_id}/get/parameters/2/schema'), 'objectids.Ref[objectids.ToolkitID]');
  assert.equal(types.get('#/components/schemas/Thing/properties/project_id'), 'objectids.ProjectID');
  const out = document.toString();
  assert.match(out, /x-go-type: "?objectids\.Ref\[objectids\.ToolkitID\]"?/);
  assert.match(out, /path: github\.com\/elitea-ng\/elitea-platform\/libs\/go\/objectids/);
});

test('an id that is not an object id and a number keep their type', () => {
  const document = YAML.parseDocument(SPEC);
  const types = typed(document);
  assert.equal(types.has('#/paths/~1projects~1{project_id}~1skills~1{skill_id}/get/parameters/3/schema'), false);
  assert.equal(types.has('#/components/schemas/Thing/properties/user_id'), false);
});

test('a version is a skill version when its name or place says skill', () => {
  assert.equal(goTypeOf('version', 'skill_version_id', '#/x'), 'SkillVersionID');
  assert.equal(goTypeOf('version', 'version_id', '#/paths/~1skills~1{id}/get'), 'SkillVersionID');
  assert.equal(goTypeOf('version', 'application_version_id', '#/components/schemas/Thing'), 'ApplicationVersionID');
  assert.equal(goTypeOf('entity', 'item_id', '#/x'), 'ObjectID');
});

test('every id of the real spec that is a uuid string gets one known Go type', () => {
  const document = YAML.parseDocument(readFileSync(SPEC_PATH, 'utf8'));
  const { done, skipped } = annotate(document, loadRules());
  assert.ok(done.length > 400, `only ${done.length} ids typed`);
  const known = /^objectids\.(Ref\[objectids\.\w+\]|\w+)$/;
  for (const entry of done) assert.match(entry.type, known, entry.pointer);
  assert.deepEqual(skipped.filter((entry) => entry.why.startsWith('no Go type')), []);
});
