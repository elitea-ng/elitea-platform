import {
  MAX_MENTION_IDS,
  TurnInputError,
  executionContractOf,
  isPeopleOnlyTurn,
  isPostedMessage,
  prepareRegeneration,
  prepareTurn,
  startTurn,
  restorePreparedTurn,
  type TurnRequest,
} from '@/api/queries/sendMessage';
import { gid } from '@/test/ids';

const UUID = '6f1c2b9e-0a7d-4c3e-9b1a-2d4e6f8a0b1c';
const Q = '0b7e5d3a-1c2f-4e6a-8b9d-0a1b2c3d4e5f';

function request(overrides: Partial<TurnRequest> = {}): TurnRequest {
  return { projectId: gid(7), conversationUuid: UUID, participantId: gid(3), questionId: Q, userInput: 'hello', ...overrides };
}

const reasonOf = (fn: () => unknown) => {
  try {
    fn();
  } catch (error) {
    return error instanceof TurnInputError ? error.reason : 'other';
  }
  return null;
};

describe('prepareTurn body bytes (ChatSendRequest)', () => {
  it('a plain send carries neither mentions nor attachments', () => {
    expect(prepareTurn(request()).bodyJson).toBe(
      `{"payload":{"user_input":"hello"},"participant_id":"${gid(3)}","question_id":"${Q}"}`,
    );
  });

  it('adds user_ids (deduped, in order) and is_mentioning_everyone only when true', () => {
    expect(prepareTurn(request({ mentions: { userIds: [gid(42), gid(9), gid(42)], everyone: false } })).bodyJson).toBe(
      `{"payload":{"user_input":"hello"},"question_id":"${Q}","user_ids":["${gid(42)}","${gid(9)}"]}`,
    );
    expect(prepareTurn(request({ mentions: { userIds: [], everyone: true } })).bodyJson).toBe(
      `{"payload":{"user_input":"hello"},"question_id":"${Q}","is_mentioning_everyone":true}`,
    );
    expect(prepareTurn(request({ mentions: { userIds: [], everyone: false } })).bodyJson).toBe(prepareTurn(request()).bodyJson);
  });

  it('adds payload.attachments with the upload filepaths', () => {
    const attachments = [
      { filepath: `/chat-attachments/${UUID}/photo-a1b2.jpg`, name: 'photo.jpg' },
      { filepath: `/chat-attachments/${UUID}/report-c3d4.pdf`, name: 'report.pdf' },
    ];
    expect(prepareTurn(request({ attachments })).bodyJson).toBe(
      `{"payload":{"user_input":"hello","attachments":[` +
        `{"filepath":"/chat-attachments/${UUID}/photo-a1b2.jpg","name":"photo.jpg"},` +
        `{"filepath":"/chat-attachments/${UUID}/report-c3d4.pdf","name":"report.pdf"}]},` +
        `"participant_id":"${gid(3)}","question_id":"${Q}"}`,
    );
  });

  it('keeps mentions and attachments on a people-only message (no model settings)', () => {
    const body = JSON.parse(
      prepareTurn(
        request({
          participantId: null,
          model: { name: 'gpt-5', projectId: null },
          mentions: { userIds: [gid(5)], everyone: true },
          attachments: [{ filepath: `/b/${UUID}/x.md`, name: 'x.md' }],
        }),
      ).bodyJson,
    );
    expect(body).toMatchObject({
      user_ids: [gid(5)],
      is_mentioning_everyone: true,
      payload: { attachments: [{ filepath: `/b/${UUID}/x.md` }] },
    });
    expect(body).not.toHaveProperty('llm_settings');
  });
});

describe('the zone of the device (issue 4932)', () => {
  it('a send names the zone when the caller has one, after every other field, and otherwise names none', () => {
    expect(prepareTurn(request({ timeZone: 'America/New_York' })).bodyJson).toBe(
      `{"payload":{"user_input":"hello"},"participant_id":"${gid(3)}","question_id":"${Q}","time_zone":"America/New_York"}`,
    );
    expect(prepareTurn(request({ timeZone: null })).bodyJson).toBe(prepareTurn(request()).bodyJson);
  });

  it('a regeneration names the zone the same way, and the same request builds the same bytes', () => {
    const regeneration = { projectId: gid(7), conversationUuid: UUID, participantId: gid(3), questionUuid: Q, answerUuid: UUID, questionText: 'again', regenerationId: UUID };
    const named = prepareRegeneration({ ...regeneration, timeZone: 'Asia/Tokyo' }).bodyJson;
    expect(JSON.parse(named)).toMatchObject({ time_zone: 'Asia/Tokyo', regeneration_id: UUID });
    expect(named).toBe(prepareRegeneration({ ...regeneration, timeZone: 'Asia/Tokyo' }).bodyJson);
    expect(JSON.parse(prepareRegeneration(regeneration).bodyJson)).not.toHaveProperty('time_zone');
  });

  it('a stored body is restored and sent as it was stored, zone included', () => {
    const prepared = prepareTurn(request({ timeZone: 'Europe/Berlin' }));
    expect(restorePreparedTurn(prepared.bodyJson, { projectId: gid(7), conversationUuid: UUID }).bodyJson).toBe(prepared.bodyJson);
  });
});

describe('prepareTurn refusals', () => {
  it('refuses a mention id that is not a GUID', () => {
    for (const id of ['42', 42, 0, ''] as unknown[]) {
      expect(reasonOf(() => prepareTurn(request({ mentions: { userIds: [id as string], everyone: false } })))).toBe('mentions');
    }
  });

  it('refuses more than 64 distinct ids, and accepts exactly 64', () => {
    const ids = Array.from({ length: MAX_MENTION_IDS }, (_, i) => gid(i + 1));
    expect(reasonOf(() => prepareTurn(request({ mentions: { userIds: ids, everyone: false } })))).toBeNull();
    expect(reasonOf(() => prepareTurn(request({ mentions: { userIds: [...ids, gid(65)], everyone: false } })))).toBe('mentions');
  });

  it.each([
    ['another conversation', `/chat-attachments/11111111-2222-4333-8444-555555555555/a.txt`],
    ['no bucket', `/${UUID}/a.txt`],
    ['a nested name', `/chat-attachments/${UUID}/dir/a.txt`],
    ['a dot-dot name', `/chat-attachments/${UUID}/..`],
    ['a relative path', `chat-attachments/${UUID}/a.txt`],
  ])('refuses a filepath with %s', (_label, filepath) => {
    expect(reasonOf(() => prepareTurn(request({ attachments: [{ filepath, name: 'a.txt' }] })))).toBe('attachments');
  });

  it('refuses an attachment without a display name', () => {
    expect(reasonOf(() => prepareTurn(request({ attachments: [{ filepath: `/b/${UUID}/a.txt`, name: ' ' }] })))).toBe(
      'attachments',
    );
  });
});

describe('restorePreparedTurn with mentions and attachments', () => {
  it('re-sends the stored bytes unchanged and reads the fields back', () => {
    const prepared = prepareTurn(
      request({
        mentions: { userIds: [gid(42)], everyone: true },
        attachments: [{ filepath: `/chat-attachments/${UUID}/a-1f2e.png`, name: 'a.png' }],
      }),
    );
    const restored = restorePreparedTurn(prepared.bodyJson, { projectId: gid(7), conversationUuid: UUID });
    expect(restored.bodyJson).toBe(prepared.bodyJson);
    expect(restored.request.mentions).toEqual({ userIds: [gid(42)], everyone: true });
    expect(restored.request.attachments).toEqual([{ filepath: `/chat-attachments/${UUID}/a-1f2e.png`, name: 'a.png' }]);
    // A retry after restore prepares to the identical bytes.
    expect(prepareTurn(restored.request).bodyJson).toBe(prepared.bodyJson);
  });

  it('refuses a stored body whose attachment points at another conversation', () => {
    const tampered = prepareTurn(request({ attachments: [{ filepath: `/b/${UUID}/a.txt`, name: 'a.txt' }] })).bodyJson.replace(
      `/b/${UUID}/`,
      '/b/11111111-2222-4333-8444-555555555555/',
    );
    expect(() => restorePreparedTurn(tampered, { projectId: gid(7), conversationUuid: UUID })).toThrow(TurnInputError);
  });
});

describe('a message for people alone (contract 1.53)', () => {
  const people = { userIds: [gid(42)], everyone: false };

  it('carries no participant and no model settings, whatever the conversation binds', () => {
    const prepared = prepareTurn(request({ participantId: gid(3), mentions: people, model: { name: 'gpt', projectId: null } }));
    const body = JSON.parse(prepared.bodyJson) as Record<string, unknown>;
    expect(body).toMatchObject({ user_ids: [gid(42)] });
    expect(body).not.toHaveProperty('participant_id');
    expect(body).not.toHaveProperty('llm_settings');
    expect(executionContractOf(prepared.request)).toBe('agent.execute.application.v1');
  });

  it('needs no participant at all, and survives the outbox round trip', () => {
    const prepared = prepareTurn(request({ participantId: null, mentions: { userIds: [], everyone: true } }));
    expect(restorePreparedTurn(prepared.bodyJson, { projectId: gid(7), conversationUuid: UUID }).bodyJson).toBe(prepared.bodyJson);
  });

  it('an addressed agent keeps the turn: participant and addressed_to are sent', () => {
    const body = JSON.parse(prepareTurn(request({ mentions: people, addressedTo: [gid(3)] })).bodyJson) as Record<string, unknown>;
    expect(body).toMatchObject({ participant_id: gid(3), addressed_to: [gid(3)], user_ids: [gid(42)] });
    expect(isPeopleOnlyTurn({ mentions: people, addressedTo: [gid(3)] })).toBe(false);
    expect(isPeopleOnlyTurn({ mentions: null, addressedTo: null })).toBe(false);
  });

  it('startTurn reads the 201 as a stored message, not a turn to stream', async () => {
    const POST = jest.fn(async () => ({
      data: { message_id: Q, created: true, turn_started: false },
      response: new Response(null, { status: 201 }),
    }));
    const started = await startTurn(prepareTurn(request({ mentions: people })), { client: { POST } as never });
    expect(isPostedMessage(started)).toBe(true);
    expect(started).toEqual({ posted: true, messageId: Q, created: true });
  });
});
