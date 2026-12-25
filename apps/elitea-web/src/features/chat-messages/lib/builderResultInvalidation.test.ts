import { QueryClient } from '@tanstack/react-query';
import { describe, expect, it, vi } from 'vitest';

import { getListApplicationsQueryKey } from '@/shared/api/generated/applications/applications';
import { getListSkillsQueryKey } from '@/shared/api/generated/skills/skills';

import { invalidateBuilderFrame } from './builderResultInvalidation';
import type { ChatStreamFrame } from './chatStreamFrame';

function toolEnd(toolName: string, output: unknown, extra: Record<string, unknown> = {}): ChatStreamFrame {
  return { type: 'agent_tool_end', response_metadata: { tool_name: toolName, tool_output: output, ...extra } } as unknown as ChatStreamFrame;
}

function spyClient(): { client: QueryClient; keys: () => unknown[] } {
  const client = new QueryClient();
  const spy = vi.spyOn(client, 'invalidateQueries').mockResolvedValue();
  return { client, keys: () => spy.mock.calls.map(([filters]) => (filters as { queryKey: unknown }).queryKey) };
}

describe('invalidateBuilderFrame', () => {
  it('refreshes the applications list when an agent was written', () => {
    const { client, keys } = spyClient();
    expect(invalidateBuilderFrame(client, '00000005-0000-4000-8001-000000000000', toolEnd('builder_apply', { entity_type: 'agent', entity_id: '00000009-0000-4000-8001-000000000000', name: 'A', op: 'create' }))).toBe(true);
    expect(keys()).toEqual([getListApplicationsQueryKey('00000005-0000-4000-8001-000000000000')]);
  });

  // #3937: the worker's own shape, `{"output": "<the tool's JSON text>"}`, read as "names no entity" and refreshed nothing.
  it('refreshes the applications list from the result as the worker streams it', () => {
    const { client, keys } = spyClient();
    const body = JSON.stringify({ id: '00000009-0000-4000-8001-000000000000', entity_type: 'agent', entity_id: '00000009-0000-4000-8001-000000000000', name: 'A', op: 'create' });
    expect(invalidateBuilderFrame(client, '00000005-0000-4000-8001-000000000000', toolEnd('builder_apply', JSON.stringify({ output: body })))).toBe(true);
    expect(keys()).toEqual([getListApplicationsQueryKey('00000005-0000-4000-8001-000000000000')]);
  });

  it('refreshes the applications list for a pipeline and the skills list for a skill', () => {
    const pipeline = spyClient();
    invalidateBuilderFrame(pipeline.client, '00000005-0000-4000-8001-000000000000', toolEnd('builder_apply', { entity_type: 'pipeline', entity_id: '00000009-0000-4000-8001-000000000000' }));
    expect(pipeline.keys()).toEqual([getListApplicationsQueryKey('00000005-0000-4000-8001-000000000000')]);
    const skill = spyClient();
    invalidateBuilderFrame(skill.client, '00000005-0000-4000-8001-000000000000', toolEnd('create_or_update_skill', 'Created Skill: [S](/app/skills/all/00000003-0000-4000-8001-000000000000).'));
    expect(skill.keys()).toEqual([getListSkillsQueryKey('00000005-0000-4000-8001-000000000000')]);
  });

  it('refreshes every builder list when the answer cannot be read', () => {
    const { client, keys } = spyClient();
    invalidateBuilderFrame(client, '00000005-0000-4000-8001-000000000000', toolEnd('builder_apply', ''));
    expect(keys()).toEqual([getListApplicationsQueryKey('00000005-0000-4000-8001-000000000000'), getListSkillsQueryKey('00000005-0000-4000-8001-000000000000')]);
  });

  it('leaves the lists alone for a refusal or a staged proposal', () => {
    const { client, keys } = spyClient();
    invalidateBuilderFrame(client, '00000005-0000-4000-8001-000000000000', toolEnd('builder_apply', { error: 'insufficient permissions inside builder_apply' }));
    invalidateBuilderFrame(client, '00000005-0000-4000-8001-000000000000', toolEnd('builder_apply', { changeset_id: 'a'.repeat(32), status: 'proposed' }));
    expect(keys()).toEqual([]);
  });

  it('leaves the lists alone for other tools, failed calls and other frames', () => {
    const { client, keys } = spyClient();
    expect(invalidateBuilderFrame(client, '00000005-0000-4000-8001-000000000000', toolEnd('remember', { status: 'active' }))).toBe(false);
    expect(invalidateBuilderFrame(client, '00000005-0000-4000-8001-000000000000', toolEnd('builder_apply', { error: 'x' }, { is_error: true }))).toBe(false);
    expect(invalidateBuilderFrame(client, '00000005-0000-4000-8001-000000000000', { ...toolEnd('builder_apply', {}), type: 'agent_tool_start' } as ChatStreamFrame)).toBe(false);
    expect(invalidateBuilderFrame(client, undefined, toolEnd('builder_apply', {}))).toBe(false);
    expect(keys()).toEqual([]);
  });
});
