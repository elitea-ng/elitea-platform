import { describe, expect, it } from 'vitest';

import { builderActions, builderEntityOf, builderEntityPath, isBuilderToolName } from './builderResult';

describe('builderEntityOf', () => {
  it('reads the entity a builder_apply created', () => {
    const output = { entity_type: 'agent', entity_id: '00000102-0000-4000-8001-000000000000', name: 'Reviewer', op: 'create', link: '/app/agents/all/00000102-0000-4000-8001-000000000000' };
    expect(builderEntityOf(output)).toEqual({ type: 'agent', id: '00000102-0000-4000-8001-000000000000', name: 'Reviewer', op: 'created' });
    expect(builderEntityOf(JSON.stringify(output))).toEqual({ type: 'agent', id: '00000102-0000-4000-8001-000000000000', name: 'Reviewer', op: 'created' });
    expect(builderEntityOf(JSON.stringify(JSON.stringify(output)))?.id).toBe('00000102-0000-4000-8001-000000000000');
  });

  it('reads a pipeline update through an MCP envelope', () => {
    const output = { content: [{ type: 'text', text: JSON.stringify({ entity_type: 'pipeline', entity_id: '00000007-0000-4000-8001-000000000000', name: 'Nightly', op: 'update' }) }] };
    expect(builderEntityOf(output)).toEqual({ type: 'pipeline', id: '00000007-0000-4000-8001-000000000000', name: 'Nightly', op: 'updated' });
  });

  // The shape the worker persists and streams for a call of the builder's MCP
  // server: `{"output": "<the tool's JSON text>"}` as text (#3936, #4106).
  it('reads the result as the worker hands it on', () => {
    const body = JSON.stringify({ id: '00000100-0000-4000-8001-000000000000', entity_type: 'agent', entity_id: '00000100-0000-4000-8001-000000000000', name: 'Parrot', op: 'create' });
    const parrot = { type: 'agent', id: '00000100-0000-4000-8001-000000000000', name: 'Parrot', op: 'created' };
    expect(builderEntityOf(JSON.stringify({ output: body }))).toEqual(parrot);
    expect(builderEntityOf({ output: body })).toEqual(parrot);
    expect(builderEntityOf({ output: JSON.stringify({ changeset_id: 'a', status: 'proposed' }) })).toBeUndefined();
  });

  it('reads the Skills Builder answer', () => {
    const text = 'Created Skill: [Changelog](/app/skills/all/00000041-0000-4000-8001-000000000000). Saved description: "d". Tell the user by that name and link.';
    expect(builderEntityOf(text)).toEqual({ type: 'skill', id: '00000041-0000-4000-8001-000000000000', name: 'Changelog', op: 'created' });
    expect(builderEntityOf(text.replace('Created', 'Updated'))?.op).toBe('updated');
  });

  it('names nothing for a refusal, a staged proposal or a delete', () => {
    expect(builderEntityOf({ error: 'insufficient permissions inside builder_apply' })).toBeUndefined();
    expect(builderEntityOf({ changeset_id: 'a'.repeat(32), status: 'proposed' })).toBeUndefined();
    expect(builderEntityOf({ status: 'applied', entity_type: 'project_context' })).toBeUndefined();
    expect(builderEntityOf('The skill was not saved: the platform could not be reached.')).toBeUndefined();
    expect(builderEntityOf({ entity_type: 'agent', entity_id: null })).toBeUndefined();
    expect(builderEntityOf(undefined)).toBeUndefined();
  });
});

describe('builder entity with GUID ids', () => {
  const guid = '0B9F6A52-3C1E-4F0A-9D57-2A6C8E1B7D44';

  it('reads a GUID entity_id', () => {
    expect(builderEntityOf({ entity_type: 'agent', entity_id: guid, name: 'Reviewer', op: 'create' })).toEqual({
      type: 'agent',
      id: guid.toLowerCase(),
      name: 'Reviewer',
      op: 'created',
    });
  });

  it('reads a GUID in a skill link', () => {
    expect(builderEntityOf(`Created Skill: [Docs](/app/skills/all/${guid})`)?.id).toBe(guid.toLowerCase());
  });

  it('still refuses text that is neither a number nor a GUID', () => {
    expect(builderEntityOf({ entity_type: 'agent', entity_id: 'abc' })).toBeUndefined();
  });
});

describe('builder tool names', () => {
  it('matches the two write tools, prefixed or not', () => {
    expect(isBuilderToolName('builder_apply')).toBe(true);
    expect(isBuilderToolName('mcp_elitea_internal_builder_builder_apply')).toBe(true);
    expect(isBuilderToolName('create_or_update_skill')).toBe(true);
    expect(isBuilderToolName('builder_propose')).toBe(false);
    expect(isBuilderToolName('remember')).toBe(false);
  });

  it('keeps only finished builder calls', () => {
    const actions = [{ name: 'builder_apply', status: 'complete' }, { name: 'builder_apply', status: 'running' }, { name: 'remember', status: 'complete' }];
    expect(builderActions(actions, 'complete')).toHaveLength(1);
  });

  it('opens each editor under the app base', () => {
    expect(builderEntityPath({ type: 'agent', id: '00000003-0000-4000-8001-000000000000', name: '', op: undefined })).toBe('/agents/all/00000003-0000-4000-8001-000000000000');
    expect(builderEntityPath({ type: 'pipeline', id: '00000003-0000-4000-8001-000000000000', name: '', op: undefined })).toBe('/pipelines/all/00000003-0000-4000-8001-000000000000');
    expect(builderEntityPath({ type: 'skill', id: '00000003-0000-4000-8001-000000000000', name: '', op: undefined })).toBe('/skills/all/00000003-0000-4000-8001-000000000000');
  });
});
