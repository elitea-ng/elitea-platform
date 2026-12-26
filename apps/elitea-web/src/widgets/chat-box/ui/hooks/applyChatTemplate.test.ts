import { describe, expect, it, vi } from 'vitest';

import type { Participant } from '@/entities/participant';

import type { ChatTemplateApplyRuntime } from './applyChatTemplate';
import { applyChatTemplate, selectionOf } from './applyChatTemplate';

const agent = { kind: 'agent', id: '0000000b-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000', name: 'Triage' } as const;
const pipeline = { kind: 'pipeline', id: '0000000c-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000', name: 'Nightly' } as const;
const toolkit = { kind: 'toolkit', id: '0000000d-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000', name: 'GitHub' } as const;
const skill = { kind: 'skill', id: '0000000e-0000-4000-8001-000000000000', project_id: '00000002-0000-4000-8001-000000000000', name: 'Release notes' } as const;

/** What the add-participant route answers for one participant: the row it made. */
function row(entityName: 'application' | 'toolkit', id: string, agentType?: string): Participant {
  return {
    id: `row-${id}`,
    entityName,
    entityMeta: { id, projectId: '00000002-0000-4000-8001-000000000000' },
    entitySettings: agentType === undefined ? {} : { agentType },
  };
}

function runtime(overrides: Partial<ChatTemplateApplyRuntime> = {}) {
  const addParticipant = vi.fn(({ participants }: { participants: readonly { entity_meta: { id?: unknown; name?: unknown }; entity_name: string }[] }) => {
    const input = participants[0];
    if (input === undefined) return Promise.resolve([]);
    return Promise.resolve([row(input.entity_name as 'application' | 'toolkit', String(input.entity_meta.id))]);
  });
  const createConversation = vi.fn(() => Promise.resolve({ id: '0000004d-0000-4000-8001-000000000000' }));
  const pinSkill = vi.fn(() => Promise.resolve());
  const value: ChatTemplateApplyRuntime = {
    projectId: '00000002-0000-4000-8001-000000000000',
    // Each agent or pipeline already carries a version, so no detail request is needed.
    fetchDetails: vi.fn(() => Promise.resolve({ version_details: { id: '00000005-0000-4000-8001-000000000000' } })),
    addParticipant,
    createConversation,
    pinSkill,
    isCurrent: () => true,
    ...overrides,
  };
  return { value, addParticipant, createConversation, pinSkill };
}

describe('applyChatTemplate', () => {
  it('creates ONE conversation and adds every participant through the add-participant route', async () => {
    const { value, addParticipant, createConversation } = runtime();
    const outcome = await applyChatTemplate([agent, toolkit], value);
    expect(createConversation).toHaveBeenCalledTimes(1);
    expect(addParticipant).toHaveBeenCalledTimes(2);
    expect(addParticipant.mock.calls[0]?.[0]).toMatchObject({ projectId: '00000002-0000-4000-8001-000000000000', conversationId: '0000004d-0000-4000-8001-000000000000' });
    expect(outcome.skipped).toEqual([]);
    expect(outcome.created).toMatchObject({ id: '0000004d-0000-4000-8001-000000000000' });
  });

  it('leaves out the participant the server refuses, names it, and still opens the chat with the rest', async () => {
    const { value, addParticipant } = runtime();
    addParticipant.mockImplementationOnce(() => Promise.reject(new Error('403')));
    const outcome = await applyChatTemplate([agent, toolkit], value);
    expect(outcome.skipped).toEqual(['Triage']);
    expect(outcome.created).toMatchObject({ id: '0000004d-0000-4000-8001-000000000000' });
    expect(addParticipant).toHaveBeenCalledTimes(2);
  });

  it('names every participant and creates no conversation when each is refused before one exists', async () => {
    const { value, createConversation } = runtime({ fetchDetails: vi.fn(() => Promise.reject(new Error('404'))) });
    const outcome = await applyChatTemplate([agent, pipeline], value);
    expect(outcome.skipped).toEqual(['Triage', 'Nightly']);
    expect(outcome.created).toBeUndefined();
    expect(createConversation).not.toHaveBeenCalled();
  });

  it('makes a single agent the active participant, and none when there are several', async () => {
    const single = await applyChatTemplate([agent], runtime().value);
    expect(single.created?.activeParticipantId).toBe('row-0000000b-0000-4000-8001-000000000000');
    const several = await applyChatTemplate([agent, pipeline], runtime().value);
    expect(several.created?.activeParticipantId).toBeUndefined();
  });

  it('never makes a toolkit or a skill active, even alone', async () => {
    expect((await applyChatTemplate([toolkit], runtime().value)).created?.activeParticipantId).toBeUndefined();
    expect((await applyChatTemplate([skill], runtime().value)).created?.activeParticipantId).toBeUndefined();
  });

  it('pins a skill to the conversation by its uuid, and names it when the pin is refused', async () => {
    const { value, pinSkill } = runtime();
    expect((await applyChatTemplate([skill], value)).skipped).toEqual([]);
    expect(pinSkill).toHaveBeenCalledWith('0000004d-0000-4000-8001-000000000000', '0000000e-0000-4000-8001-000000000000');
    pinSkill.mockImplementationOnce(() => Promise.reject(new Error('409')));
    const refused = await applyChatTemplate([skill], value);
    expect(refused.skipped).toEqual(['Release notes']);
    expect(refused.created).toMatchObject({ id: '0000004d-0000-4000-8001-000000000000' });
  });

  it('adds a toolkit with the type and settings its row has, and refuses one the person cannot read', async () => {
    const { value, addParticipant } = runtime({
      fetchDetails: vi.fn((_type, id) => Promise.resolve(id === '0000000d-0000-4000-8001-000000000000' ? { id: '0000000d-0000-4000-8001-000000000000', type: 'github', settings: { url: 'https://example.test' } } : {})),
    });
    const outcome = await applyChatTemplate([toolkit, { ...toolkit, id: '00000063-0000-4000-8001-000000000000', name: 'Hidden' }], value);
    expect(addParticipant).toHaveBeenCalledTimes(1);
    expect(addParticipant.mock.calls[0]?.[0].participants[0]).toMatchObject({ entity_name: 'toolkit', entity_settings: { toolkit_type: 'github' } });
    expect(outcome.skipped).toEqual(['Hidden']);
  });

  it('adds an MCP with its type and adds nothing once the chat it was for is gone', async () => {
    const { value, addParticipant } = runtime({ fetchDetails: vi.fn(() => Promise.resolve({ id: '0000000d-0000-4000-8001-000000000000', type: 'mcp_github', meta: {} })) });
    await applyChatTemplate([{ ...toolkit, kind: 'mcp' }], value);
    expect(addParticipant.mock.calls[0]?.[0].participants[0]).toMatchObject({ entity_settings: { toolkit_type: 'mcp_github' } });
    const gone = runtime({ isCurrent: () => false });
    const outcome = await applyChatTemplate([agent, toolkit], gone.value);
    expect(gone.addParticipant).not.toHaveBeenCalled();
    expect(outcome.created).toBeUndefined();
  });

  it('asks for the picks the "+" menu sends: a pipeline as a pipeline, an MCP as a toolkit marked mcp', () => {
    expect(selectionOf(pipeline)).toMatchObject({ participantType: 'pipeline', agent_type: 'pipeline', id: '0000000c-0000-4000-8001-000000000000' });
    expect(selectionOf({ ...toolkit, kind: 'mcp' })).toMatchObject({ participantType: 'toolkit', meta: { mcp: true } });
    expect(selectionOf(agent)).toMatchObject({ participantType: 'application', project_id: '00000002-0000-4000-8001-000000000000' });
  });
});
