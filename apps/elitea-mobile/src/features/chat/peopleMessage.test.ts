import { TurnStartError, startTurn, type PreparedTurn } from '@/api/queries/sendMessage';
import { sendPeopleMessage } from '@/features/chat/peopleMessage';

jest.mock('@/api/queries/sendMessage', () => {
  const actual = jest.requireActual('@/api/queries/sendMessage');
  return { ...actual, startTurn: jest.fn() };
});
jest.mock('@/sync/appOutbox', () => ({ handOffToOutbox: jest.fn(async () => true) }));

const prepared = {} as PreparedTurn;
const deps = { conversationRef: '42', onStored: jest.fn() };
const refuse = (error: TurnStartError) => (startTurn as jest.Mock).mockRejectedValueOnce(error);

describe('sendPeopleMessage refusals (ADR-0058 E6.9, issue 3510)', () => {
  it("words a suspension's 409 by its blocked notice, never by its text", async () => {
    refuse(
      new TurnStartError({ kind: 'conflict', message: 'An administrator stopped this agent.', retryable: false }, undefined, undefined, {
        kind: 'suspended',
        reported: true,
      }),
    );
    expect(await sendPeopleMessage(prepared, deps)).toBe('This agent is suspended.');
  });

  it("keeps the server's text for a refusal without a notice", async () => {
    refuse(new TurnStartError({ kind: 'rejected', status: 403, message: 'Not allowed here.' }));
    expect(await sendPeopleMessage(prepared, deps)).toBe('Not allowed here.');
    expect(deps.onStored).not.toHaveBeenCalled();
  });
});
