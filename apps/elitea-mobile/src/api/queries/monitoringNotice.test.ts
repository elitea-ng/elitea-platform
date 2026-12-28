import { fetchMonitoringNotice } from '@/api/queries/monitoringNotice';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { FAKE_ORIGIN, fakeServer } from '@/test/fakeServer';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

const ROUTE = `/projects/${gid(7)}/agent_monitoring/notice`;

beforeEach(() => {
  __resetSessionForTests();
  setSession({ serverOrigin: FAKE_ORIGIN, projectId: gid(7) });
  setCredential({ kind: 'pat', token: 't' });
});

describe('the chat notice of agent monitoring (client contract 1.149)', () => {
  it.each([true, false])('reads chat_history_scored: %s', async (scored) => {
    const server = fakeServer();
    server.on('GET', ROUTE, { status: 200, body: { chat_history_scored: scored } });
    await expect(fetchMonitoringNotice(gid(7), server.client)).resolves.toBe(scored);
  });

  it('a refusal is an error, not "nothing is scored"', async () => {
    const server = fakeServer();
    server.on('GET', ROUTE, { status: 403, body: { error: 'forbidden' } });
    await expect(fetchMonitoringNotice(gid(7), server.client)).rejects.toThrow('403');
  });
});
