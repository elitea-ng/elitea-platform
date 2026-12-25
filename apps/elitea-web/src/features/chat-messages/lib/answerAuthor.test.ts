import { describe, expect, it } from 'vitest';

import type { MessageGroupWire, MessageParticipantWire } from '@/entities/message/lib/wire';

import { answerAuthor, participantIconUrl } from './answerAuthor';
import { convertMessagesToChatHistory } from './convertMessagesToChatHistory';

const participants: MessageParticipantWire[] = [
  { id: '00000001-0000-4000-8001-000000000000', entity_name: 'user', kind: 'human', meta: { user_name: 'Ann' } },
  {
    id: '00000002-0000-4000-8001-000000000000',
    entity_name: 'application',
    kind: 'agent',
    entity_meta: { id: '00000041-0000-4000-8001-000000000000', name: 'release-bot' },
    entity_settings: { icon_meta: { url: '/api/v2/artifacts/mira.png', name: 'mira.png' } },
    persona: { display_name: 'Mira', role: 'Release manager' },
  },
  { id: '00000003-0000-4000-8001-000000000000', entity_name: 'application', kind: 'agent', entity_meta: { id: '00000042-0000-4000-8001-000000000000', name: 'CI Doctor' } },
];

function group(fields: Partial<MessageGroupWire>): MessageGroupWire {
  return { id: '00000010-0000-4000-8001-000000000000', uuid: 'g-10', content: 'hi', created_at: '2026-11-06T00:00:00Z', reply_to_id: '00000009-0000-4000-8001-000000000000', ...fields };
}

describe('answerAuthor', () => {
  it('reads the participant, the persona and the icon', () => {
    expect(answerAuthor(group({ author_participant_id: '00000002-0000-4000-8001-000000000000', author_kind: 'agent', addressed_to: [] }), participants)).toEqual({
      authorParticipantId: '00000002-0000-4000-8001-000000000000',
      messageClass: 'agent_to_humans',
      personaName: 'Mira',
      authorRole: 'Release manager',
      authorIconUrl: '/api/v2/artifacts/mira.png',
      authorApplicationId: '00000041-0000-4000-8001-000000000000',
    });
  });

  it('the application id is read only from an application participant', () => {
    const user = { id: '00000007-0000-4000-8001-000000000000', entity_name: 'user', kind: 'human', entity_meta: { id: '00000005-0000-4000-8001-000000000000' } } as MessageParticipantWire;
    expect(answerAuthor(group({ author_participant_id: '00000007-0000-4000-8001-000000000000' }), [user]).authorApplicationId).toBeUndefined();
    expect(answerAuthor(group({ author_participant_id: '00000003-0000-4000-8001-000000000000' }), participants).authorApplicationId).toBe('00000042-0000-4000-8001-000000000000');
  });

  it('classes agent-to-agent talk from visibility or the roster', () => {
    expect(answerAuthor(group({ author_participant_id: '00000002-0000-4000-8001-000000000000', author_kind: 'agent', visibility: 'side' }), participants).messageClass).toBe('agent_to_agent');
    expect(answerAuthor(group({ author_participant_id: '00000002-0000-4000-8001-000000000000', author_kind: 'agent', addressed_to: ['00000003-0000-4000-8001-000000000000'] }), participants).messageClass).toBe('agent_to_agent');
    expect(answerAuthor(group({ author_participant_id: '00000002-0000-4000-8001-000000000000', author_kind: 'agent', addressed_to: ['00000001-0000-4000-8001-000000000000'] }), participants).messageClass).toBe('agent_to_humans');
  });

  it('a row from before contract 1.38 is an answer to people with no persona', () => {
    expect(answerAuthor(group({ author_participant_id: '00000003-0000-4000-8001-000000000000' }), participants)).toEqual({ authorParticipantId: '00000003-0000-4000-8001-000000000000', messageClass: 'agent_to_humans', authorApplicationId: '00000042-0000-4000-8001-000000000000' });
    expect(answerAuthor(group({}), participants)).toEqual({ messageClass: 'agent_to_humans' });
  });
});

describe('participantIconUrl', () => {
  it('takes a same-origin path only', () => {
    const icon = (url: unknown): MessageParticipantWire => ({ id: '00000009-0000-4000-8001-000000000000', entity_settings: { icon_meta: { url } } });
    expect(participantIconUrl(icon('/a.png'))).toBe('/a.png');
    for (const bad of ['https://cdn.example/a.png', '//evil.example/a.png', '/\\evil.example/a.png', 'javascript:alert(1)', 'http://x/a.png', '', 7]) expect(participantIconUrl(icon(bad))).toBeUndefined();
    expect(participantIconUrl({ id: '00000009-0000-4000-8001-000000000000', meta: { icon_meta: { url: '/m.png' } } })).toBe('/m.png');
  });
});

describe('convertMessagesToChatHistory', () => {
  it('names an answer by the persona and carries its avatar fields', () => {
    const [answer] = convertMessagesToChatHistory([group({ author_participant_id: '00000002-0000-4000-8001-000000000000', author_kind: 'agent', cause: 'heartbeat' })], participants);
    expect(answer).toMatchObject({
      authorName: 'Mira',
      authorParticipantId: '00000002-0000-4000-8001-000000000000',
      authorRole: 'Release manager',
      authorIconUrl: '/api/v2/artifacts/mira.png',
      messageClass: 'heartbeat',
    });
  });

  it('reads the avatar pack from avatar_pack_v1 (contract 1.49) and from avatar_pack (1.46 to 1.48)', () => {
    const url = `/api/v2/agent_media/00000001-0000-4000-8001-000000000000/${'ab'.repeat(32)}.png`;
    const pack = { schema: 'elitea.avatar_pack/v1', slots: { still: { url } } };
    for (const persona of [{ avatar_pack_v1: pack }, { avatar_pack: pack }]) {
      const withPack: MessageParticipantWire[] = [{ id: '00000002-0000-4000-8001-000000000000', entity_name: 'application', kind: 'agent', persona }];
      const [answer] = convertMessagesToChatHistory([group({ author_participant_id: '00000002-0000-4000-8001-000000000000' })], withPack);
      expect(answer).toMatchObject({ authorAvatarPack: { slots: { still: { url } } } });
    }
  });

  it('keeps the agent name when the agent has no persona', () => {
    const [answer] = convertMessagesToChatHistory([group({ author_participant_id: '00000003-0000-4000-8001-000000000000' })], participants);
    expect(answer?.authorName).toBe('CI Doctor');
    expect(answer?.authorRole).toBeUndefined();
  });
});
