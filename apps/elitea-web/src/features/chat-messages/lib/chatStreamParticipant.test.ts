/**
 * Client contract 1.38 on the live stream: the run's `participant_id` names
 * the answer's avatar; `agent_state` never touches the transcript.
 */
import { describe, expect, it } from 'vitest';

import { applyChatStreamFrame, type ChatStreamContext } from './chatStreamReducer';
import { recordStreamFailure } from './chatStreamSettle';
import type { ChatMessage } from './convertMessagesToChatHistory';

const MESSAGE_ID = '63c6d989-2860-5d68-9e3e-3587c63350d3';
const CONTEXT: ChatStreamContext = { name: 'Agent', now: () => '2026-08-13T00:00:00.000Z' };
const pending: ChatMessage = { id: MESSAGE_ID, role: 'assistant', name: 'Agent', content: '', createdAt: '2026-08-13T00:00:00.000Z', isStreaming: true, isLoading: true };

describe('the answer participant', () => {
  it('stamps the participant of the run on its answer', () => {
    const next = applyChatStreamFrame([pending], { type: 'agent_llm_chunk', message_id: MESSAGE_ID, content: 'Hi', participant_id: '00000004-0000-4000-8001-000000000000', addressed_to: [] }, CONTEXT);
    expect(next[0]?.authorParticipantId).toBe('00000004-0000-4000-8001-000000000000');
    expect(next[0]?.content).toBe('Hi');
  });

  it('keeps the same array when the participant is already stamped or absent', () => {
    const stamped = [{ ...pending, authorParticipantId: '00000004-0000-4000-8001-000000000000' }];
    const frame = { type: 'agent_tool_start', message_id: MESSAGE_ID, participant_id: '00000004-0000-4000-8001-000000000000', response_metadata: { tool_run_id: 'r1', tool_name: 'x' } } as const;
    expect(applyChatStreamFrame(stamped, frame, CONTEXT)[0]?.authorParticipantId).toBe('00000004-0000-4000-8001-000000000000');
    const unnamed = applyChatStreamFrame([pending], { type: 'agent_llm_chunk', message_id: MESSAGE_ID, content: 'Hi' }, CONTEXT);
    expect(unnamed[0]?.authorParticipantId).toBeUndefined();
  });

  it('agent_state only names the answering participant', () => {
    const history = [pending];
    const next = applyChatStreamFrame(history, { type: 'agent_state', message_id: MESSAGE_ID, participant_id: '00000004-0000-4000-8001-000000000000', state: 'thinking' }, CONTEXT);
    expect(next[0]).toEqual({ ...pending, authorParticipantId: '00000004-0000-4000-8001-000000000000' });
    expect(applyChatStreamFrame(next, { type: 'agent_state', message_id: MESSAGE_ID, participant_id: '00000004-0000-4000-8001-000000000000', state: 'speaking' }, CONTEXT)).toBe(next);
  });

  it('stamps the agent behind the participant, even when the participants arrive after the first frame', () => {
    const frame = { type: 'agent_state', message_id: MESSAGE_ID, participant_id: '00000004-0000-4000-8001-000000000000', state: 'thinking' } as const;
    const early = applyChatStreamFrame([pending], frame, CONTEXT);
    expect(early[0]?.authorApplicationId).toBeUndefined();
    const participants = [{ id: '00000004-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000041-0000-4000-8001-000000000000' } }] as unknown as ChatStreamContext['participants'];
    const late = applyChatStreamFrame(early, frame, { ...CONTEXT, participants });
    expect(late[0]).toEqual({ ...pending, authorParticipantId: '00000004-0000-4000-8001-000000000000', authorApplicationId: '00000041-0000-4000-8001-000000000000' });
    expect(applyChatStreamFrame(late, frame, { ...CONTEXT, participants })).toBe(late);
  });

  const TEAM = [
    { id: '00000004-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000041-0000-4000-8001-000000000000', name: 'Scout' } },
    { id: '00000005-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000042-0000-4000-8001-000000000000', name: 'Scribe' }, persona: { display_name: 'The Scribe', role: 'Writer' } },
    { id: '00000006-0000-4000-8001-000000000000', entity_name: 'dummy', entity_meta: {} },
  ] as unknown as ChatStreamContext['participants'];

  it('names the agent that answers, not the one the composer has selected (issue 3931)', () => {
    const next = applyChatStreamFrame([pending], { type: 'agent_llm_chunk', message_id: MESSAGE_ID, content: 'Hi', participant_id: '00000005-0000-4000-8001-000000000000' }, { ...CONTEXT, participantId: '00000004-0000-4000-8001-000000000000', participants: TEAM });
    expect(next[0]).toMatchObject({ authorParticipantId: '00000005-0000-4000-8001-000000000000', authorName: 'The Scribe', authorRole: 'Writer', authorApplicationId: '00000042-0000-4000-8001-000000000000' });
  });

  it('adds the role when it reaches the participants after the first frame', () => {
    const frame = { type: 'agent_state', message_id: MESSAGE_ID, participant_id: '00000005-0000-4000-8001-000000000000', state: 'thinking' } as const;
    const bare = [{ id: '00000005-0000-4000-8001-000000000000', entity_name: 'application', entity_meta: { id: '00000042-0000-4000-8001-000000000000' }, persona: { display_name: 'The Scribe' } }] as unknown as ChatStreamContext['participants'];
    const early = applyChatStreamFrame([pending], frame, { ...CONTEXT, participants: bare });
    expect(early[0]).not.toHaveProperty('authorRole');
    const late = applyChatStreamFrame(early, frame, { ...CONTEXT, participants: TEAM });
    expect(late[0]).toMatchObject({ authorName: 'The Scribe', authorRole: 'Writer' });
    expect(applyChatStreamFrame(late, frame, { ...CONTEXT, participants: TEAM })).toBe(late);
  });

  it('names a new answer from the participant the turn went to, and the frame corrects it (issue 3931)', () => {
    const context = { ...CONTEXT, participantId: '00000005-0000-4000-8001-000000000000', participants: TEAM };
    const created = applyChatStreamFrame([], { type: 'agent_start', message_id: MESSAGE_ID }, context);
    expect(created[0]).toMatchObject({ authorName: 'The Scribe' });
    // The memory key of an agent comes only from the participant that the stream names.
    expect(created[0]).not.toHaveProperty('authorApplicationId');
    const corrected = applyChatStreamFrame(created, { type: 'agent_llm_chunk', message_id: MESSAGE_ID, content: 'Hi', participant_id: '00000004-0000-4000-8001-000000000000' }, context);
    expect(corrected[0]).toMatchObject({ authorParticipantId: '00000004-0000-4000-8001-000000000000', authorName: 'Scout', authorApplicationId: '00000041-0000-4000-8001-000000000000' });
    expect(corrected[0]).not.toHaveProperty('authorRole');
  });

  it('names a refused turn after the participant it went to (issue 3931)', () => {
    const [refused] = recordStreamFailure([], 'refused', { ...CONTEXT, participantId: '00000005-0000-4000-8001-000000000000', participants: TEAM });
    expect(refused?.authorName).toBe('The Scribe');
  });

  it('leaves a model answer to the caption of the conversation', () => {
    const next = applyChatStreamFrame([pending], { type: 'agent_llm_chunk', message_id: MESSAGE_ID, content: 'Hi', participant_id: '00000006-0000-4000-8001-000000000000' }, { ...CONTEXT, participants: TEAM });
    expect(next[0]?.authorParticipantId).toBe('00000006-0000-4000-8001-000000000000');
    expect(next[0]).not.toHaveProperty('authorName');
  });
});
