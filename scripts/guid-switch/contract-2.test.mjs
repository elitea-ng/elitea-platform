import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import test from 'node:test';
import { CONTRACT_VERSION, RULES_PATH, SPEC_PATH, applyFixes, classify, guidFor, isIdName, loadRules, mergeSecond, snake, transform } from './contract-2.mjs';

const YAML = createRequire(new URL('../ci/package.json', import.meta.url))('yaml');

const rules = {
  contexts: [
    { name: 'id', pointer: '^#/paths/~1admin~1', decision: 'stay', regex: /^#\/paths\/~1admin~1/ },
    { name: 'owner_id', pointer: '^#/components/schemas/Token/', decision: 'stay', regex: /^#\/components\/schemas\/Token\// },
    { name: 'owner_id', pointer: '^#/components/schemas/Agent/', decision: 'guid', kind: 'project', regex: /^#\/components\/schemas\/Agent\// },
  ],
  ids: { Agent: 'agent', Message: 'stay' },
  names: { project_id: 'project', application_id: 'agent', version_id: 'version' },
  patterns: [{ match: '_project_id$', kind: 'project', regex: /_project_id$/ }],
  stay: new Set(['user_id']),
  stayPatterns: [/_user_id$/],
};

const SPEC = `openapi: "3.0.3"
info:
  title: t
  version: "2.0.0"
  x-elitea-client-contract: "1.150"
paths:
  /projects/{project_id}/agents/{application_id}:
    parameters:
      - name: project_id
        in: path
        required: true
        schema: { type: integer, format: int64 }
    get:
      parameters:
        - name: application_id
          in: path
          required: true
          schema:
            type: integer
            minimum: 1
        - name: user_id
          in: query
          schema: { type: integer }
      responses:
        '200':
          description: ok
          content:
            application/json:
              schema:
                $ref: '#/components/schemas/Agent'
              example:
                id: 7
                project_id: 3 # the project
                user_id: 9
                version_ids: [1, 2]
components:
  schemas:
    Agent:
      type: object
      properties:
        id:
          type: integer
          format: int64
        project_id: { type: integer, minimum: 1 }
        owner_id: { type: integer }
        user_id: { type: integer }
        version_id:
          oneOf:
            - { type: string }
            - { type: integer }
        version_ids:
          type: array
          items:
            type: integer
        parent_project_id: {type: string, pattern: '^[1-9][0-9]*$'}
      example:
        id: 7
        project_id: 3
        owner_id: 3
        user_id: 9
        version_id: 12
        version_ids: [1, 2]
    PlatformRow:
      type: object
      properties:
        project_id: { type: integer, nullable: true }
      example:
        project_id: 0
    Token:
      type: object
      properties:
        owner_id: { type: integer }
    Message:
      type: object
      properties:
        id: { type: integer }
`;

const run = (source = SPEC) => {
  const result = transform(source, rules);
  assert.deepEqual(result.problems, []);
  return { ...result, doc: YAML.parse(result.text) };
};

test('the names of ids are read in camelCase and plural too', () => {
  assert.equal(snake('projectID'), 'project_id');
  assert.equal(snake('conversationUUID'), 'conversation_uuid');
  assert.equal(isIdName('version_ids'), true);
  assert.equal(isIdName('identifier'), false);
  assert.equal(isIdName('Last-Event-ID'), true);
});

test('a context is read before the schema, the schema before the name', () => {
  assert.equal(classify(rules, { name: 'id', pointer: '#/paths/~1admin~1x/parameters/0/schema' }).decision, 'stay');
  assert.deepEqual(classify(rules, { name: 'id', pointer: '#/components/schemas/Agent/properties/id' }), { decision: 'guid', kind: 'agent', why: 'ids: Agent' });
  assert.equal(classify(rules, { name: 'owner_id', pointer: '#/components/schemas/Token/properties/owner_id' }).decision, 'stay');
  assert.equal(classify(rules, { name: 'owner_id', pointer: '#/components/schemas/Agent/properties/owner_id' }).kind, 'project');
  assert.equal(classify(rules, { name: 'author_project_id', pointer: '#/x' }).kind, 'project');
  assert.equal(classify(rules, { name: 'created_by_user_id', pointer: '#/x' }).decision, 'stay');
  assert.equal(classify(rules, { name: 'something_id', pointer: '#/x' }), null);
});

test('an integer id becomes a uuid string and loses its number keywords', () => {
  const { doc } = run();
  const agent = doc.components.schemas.Agent.properties;
  assert.deepEqual(agent.id, { type: 'string', format: 'uuid' });
  assert.deepEqual(agent.project_id, { type: 'string', format: 'uuid' });
  assert.deepEqual(doc.paths['/projects/{project_id}/agents/{application_id}'].parameters[0].schema, { type: 'string', format: 'uuid' });
  assert.deepEqual(doc.paths['/projects/{project_id}/agents/{application_id}'].get.parameters[0].schema, { type: 'string', format: 'uuid' });
});

test('a user id keeps its number, and so does an id a context says stays', () => {
  const { doc } = run();
  assert.deepEqual(doc.components.schemas.Agent.properties.user_id, { type: 'integer' });
  assert.deepEqual(doc.components.schemas.Token.properties.owner_id, { type: 'integer' });
  assert.deepEqual(doc.components.schemas.Message.properties.id, { type: 'integer' });
  assert.deepEqual(doc.paths['/projects/{project_id}/agents/{application_id}'].get.parameters[1].schema, { type: 'integer' });
});

test('a string or an integer becomes the one uuid string', () => {
  const { doc, text } = run();
  assert.deepEqual(doc.components.schemas.Agent.properties.version_id, { type: 'string', format: 'uuid' });
  assert.doesNotMatch(text, /oneOf/);
});

test('an array of numbers becomes an array of uuid strings, and a digit pattern goes', () => {
  const { doc } = run();
  assert.deepEqual(doc.components.schemas.Agent.properties.version_ids, { type: 'array', items: { type: 'string', format: 'uuid' } });
  assert.deepEqual(doc.components.schemas.Agent.properties.parent_project_id, { type: 'string', format: 'uuid' });
});

test('examples follow the schema: the same number is the same GUID', () => {
  const { doc } = run();
  const example = doc.components.schemas.Agent.example;
  assert.equal(example.id, guidFor('agent', 7));
  assert.equal(example.project_id, guidFor('project', 3));
  assert.equal(example.owner_id, guidFor('project', 3));
  assert.equal(example.user_id, 9);
  assert.equal(example.version_id, guidFor('version', 12));
  assert.deepEqual(example.version_ids, [guidFor('version', 1), guidFor('version', 2)]);
  const response = doc.paths['/projects/{project_id}/agents/{application_id}'].get.responses['200'].content['application/json'].example;
  assert.equal(response.id, guidFor('agent', 7));
  assert.equal(response.user_id, 9);
  assert.equal(doc.components.schemas.PlatformRow.example.project_id, null, '0 was the platform');
});

test('comments and the text around a change stay', () => {
  const { text } = run();
  assert.match(text, /project_id: "[0-9a-f-]{36}" # the project/);
  assert.match(text, /^openapi: "3\.0\.3"$/m);
});

test('the contract version is 2.0', () => {
  assert.equal(CONTRACT_VERSION, '2.0');
  assert.equal(run().doc.info['x-elitea-client-contract'], '2.0');
});

test('running it again changes nothing', () => {
  const once = run();
  const twice = run(once.text);
  assert.equal(twice.text, once.text);
});

test('an integer id that no rule names stops the run and the text stays', () => {
  const source = SPEC.replace('user_id: { type: integer }\n        version_id', 'user_id: { type: integer }\n        widget_id: { type: integer }\n        version_id');
  const result = transform(source, rules);
  assert.equal(result.problems.length, 1);
  assert.match(result.problems[0], /widget_id: integer has no rule/);
  assert.equal(result.text, source);
});

test('an id schema with no line in the rules stops the run, a string id of another name does not', () => {
  const unknown = transform(SPEC.replace('    Message:', '    Widget:\n      type: object\n      properties:\n        id: { type: string }\n    Message:'), rules);
  assert.match(unknown.problems.join('\n'), /Widget\/properties\/id {2}id: string has no rule/);
  const other = transform(SPEC.replace('        user_id: { type: integer }\n        version_id', '        user_id: { type: integer }\n        run_id: { type: string }\n        version_id'), rules);
  assert.deepEqual(other.problems, []);
});

test('a number in an example that is not a number or a uuid is reported', () => {
  const result = transform(SPEC.replace('        project_id: 3\n        owner_id', '        project_id: three\n        owner_id'), rules);
  assert.match(result.problems.join('\n'), /example "three" is neither a number nor a uuid/);
});

test('guidFor is stable, differs by kind and number, and has the form of version 4', () => {
  assert.equal(guidFor('project', 3), guidFor('project', 3));
  assert.notEqual(guidFor('project', 3), guidFor('agent', 3));
  assert.notEqual(guidFor('project', 3), guidFor('project', 4));
  assert.match(guidFor('project', 3), /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
});

test('the rules settle every id of v2.yaml, and a second run changes nothing', () => {
  const real = readFileSync(SPEC_PATH, 'utf8');
  const first = transform(real, loadRules());
  assert.deepEqual(first.problems, []);
  const second = transform(first.text, loadRules());
  assert.deepEqual(second.problems, []);
  assert.equal(second.text, first.text);
});

test('a text fix applies once, is repeatable, and a text that is not there is reported', () => {
  const fixes = [{ why: 'x', from: 'name: a', to: 'name: {{guid:agent:7}}' }];
  const problems = [];
  const once = applyFixes('name: a\n', fixes, problems);
  assert.equal(once, `name: ${guidFor('agent', 7)}\n`);
  assert.equal(applyFixes(once, fixes, problems), once);
  assert.deepEqual(problems, []);
  applyFixes('other\n', fixes, problems);
  applyFixes('name: a name: a\n', fixes, problems);
  assert.equal(problems.length, 2);
});

test('the entity of a participant is one GUID, and the target of a security signal is a plain string', () => {
  const real = transform(readFileSync(SPEC_PATH, 'utf8'), loadRules()).text;
  const spec = YAML.parse(real);
  const id = spec.components.schemas.ConversationParticipant.properties.entity_meta.properties.id;
  assert.deepEqual([id.type, id.format, id.oneOf], ['string', 'uuid', undefined]);
  const target = spec.components.schemas.SecuritySignalTarget;
  assert.equal(target.properties.id.format, undefined);
  assert.match(target.example.id, /^[0-9a-f]{8}-/);
});

test('no GUID field and no GUID parameter says that 0 means no object or the platform; null does', () => {
  const spec = YAML.parse(readFileSync(SPEC_PATH, 'utf8'));
  const zero = /(\b0\b (is|for) (a |the |an )?(platform|egress|hire|new|agent|every)|\bis 0\b|\bor 0 for\b|0 is (an agent|the platform)|project 0|\(0 is)/;
  const bad = [];
  const walk = (node, pointer) => {
    if (!node || typeof node !== 'object') return;
    if (node.format === 'uuid' && typeof node.description === 'string' && zero.test(node.description)) bad.push(pointer);
    if (node.in && node.schema?.format === 'uuid' && zero.test(node.description ?? '')) bad.push(pointer);
    for (const [key, value] of Object.entries(node)) walk(value, `${pointer}/${key}`);
  };
  walk(spec, '#');
  assert.deepEqual(bad, []);
  const schemas = spec.components.schemas;
  for (const [schema, name] of [['Notification', 'project_id'], ['SecuritySignalSummary', 'project_id'], ['ResolvedToolkitRef', 'toolkit_id'], ['PermissionTrimmingItem', 'project_id']]) {
    assert.equal(schemas[schema].properties[name].nullable, true, `${schema}.${name}`);
    assert.ok(schemas[schema].required.includes(name), `${schema}.${name} stays required`);
  }
  assert.equal(schemas.SecuritySignalRouteWrite.properties.include_platform.type, 'boolean');
  assert.ok(spec.paths['/elitea_core/run_caps/prompt_lib/{project_id}'].get);
  assert.ok(spec.paths['/elitea_core/remote_toolkit_call/prompt_lib/{project_id}/platform_mcp'].post);
});

test('the second rule set moves users, messages and the other objects, and the first set does not', () => {
  const first = loadRules(RULES_PATH, { second: false });
  const both = loadRules();
  const where = (name) => ({ name, pointer: '#/components/schemas/Thing/properties/x' });
  for (const [name, kind] of [['user_id', 'user'], ['approver_user_id', 'user'], ['created_by', 'user'], ['message_group_id', 'message'], ['author_participant_id', 'participant'], ['addressed_to', 'participant'], ['release_id', 'release'], ['configuration_id', 'configuration'], ['listing_id', 'listing'], ['folder_id', 'folder'], ['notification_id', 'notification'], ['dataset_id', 'object']]) {
    assert.notEqual(classify(first, where(name))?.decision, 'guid', `${name} is not in the first set`);
    assert.deepEqual([classify(both, where(name))?.decision, classify(both, where(name))?.kind], ['guid', kind], name);
  }
  // A name the second set does not list keeps its number.
  assert.equal(classify(both, where('step_id'))?.decision, 'stay');
  // A name of the first set is not changed by the second.
  assert.deepEqual([classify(both, where('project_id'))?.decision, classify(both, where('project_id'))?.kind], ['guid', 'project']);
});

test('the second set is laid over a copy: the first rules are not changed', () => {
  const first = { names: { a_id: 'agent' }, stay: { names: ['user_id'], patterns: ['x$'] }, ids: { A: 'stay' } };
  const merged = mergeSecond(first, { unstay: { names: ['user_id'] }, names: { user_id: 'user' }, ids: { A: 'user' } });
  assert.deepEqual(first.stay.names, ['user_id']);
  assert.deepEqual(merged.stay.names, []);
  assert.deepEqual(merged.stay.patterns, ['x$']);
  assert.deepEqual([merged.names.user_id, merged.names.a_id, merged.ids.A], ['user', 'agent', 'user']);
});

test('the only integer ids left are rows of a journal and rows with no object of their own', () => {
  const { decisions } = transform(readFileSync(SPEC_PATH, 'utf8'), loadRules());
  const left = decisions.filter((d) => d.decision === 'stay' && /integer/.test(d.type)).map((d) => d.pointer.replace('#/components/schemas/', '').replace('/properties/', '.'));
  assert.deepEqual(left.sort(), [
    'AdministrationAccessReviewExportEntry.id', 'AdministrationCentralOverrideEntry.id', 'AuditChainBreak.row_id', 'AuditExportChainBreak.link_id',
    'AuditExportChainLink.id', 'AuditSpan.id', 'ChainAcknowledgedBreak.link_id', 'ElevationReviewChange.id', 'ProjectQuota.id', 'VersionToolRef.id',
  ]);
});

test('an example of a oneOf follows the branch its kind names, and a parameter example is converted', () => {
  const spec = `openapi: "3.0.3"
info: { title: t, version: "1", x-elitea-client-contract: "2.0" }
paths:
  /x:
    get:
      parameters:
        - name: user_ids
          in: query
          schema: { type: array, items: { type: integer } }
          example: [4]
components:
  schemas:
    Tag:
      type: object
      properties:
        kind: { type: string, enum: [tag] }
        id: { type: integer }
    AuditSpan:
      type: object
      properties:
        kind: { type: string, enum: [span] }
        id: { type: integer }
    Row:
      oneOf:
        - $ref: '#/components/schemas/Tag'
        - $ref: '#/components/schemas/AuditSpan'
    Rows:
      type: object
      properties:
        rows: { type: array, items: { $ref: '#/components/schemas/Row' } }
      example:
        rows: [{ kind: tag, id: 5 }, { kind: span, id: 6 }]
`;
  const result = transform(spec, { ...loadRules(), textFixes: [] });
  assert.deepEqual(result.problems, []);
  const doc = YAML.parse(result.text);
  assert.deepEqual(doc.components.schemas.Rows.example.rows, [{ kind: 'tag', id: guidFor('object', 5) }, { kind: 'span', id: 6 }]);
  assert.deepEqual(doc.paths['/x'].get.parameters[0].example, [guidFor('user', 4)]);
  assert.equal(guidFor('user', 4), '00000000-0000-4000-8000-001000000004');
});
