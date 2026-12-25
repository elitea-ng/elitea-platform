import { queryClient } from '@/api/queryClient';
import { inFlightCount, projectScope, registerAbortable, abortAll } from '@/lib/abortRegistry';
import { SECURE_KEYS, bindWorkspace } from '@/security/secureStorage';
import { selectProject } from '@/state/projectSelection';
import { __resetSessionForTests, getSession, setSession } from '@/state/session';
import type { FakeSecureStore } from '@/test/fakeSecureStore';

import { TEST_WORKSPACE, wsKey } from '@/test/fakeSecureStore';
import { gid } from '@/test/ids';
jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
const fake = jest.requireMock<FakeSecureStore>('expo-secure-store');

beforeEach(() => {
  bindWorkspace(TEST_WORKSPACE);
  __resetSessionForTests();
  abortAll();
  queryClient.clear();
  fake.values.clear();
});

describe('selectProject', () => {
  it('stops the old project streams, drops its cache and persists the choice', async () => {
    setSession({ projectId: gid(1) });
    const oldStream = new AbortController();
    const otherWork = new AbortController();
    registerAbortable(oldStream, projectScope(gid(1)));
    registerAbortable(otherWork);
    queryClient.setQueryData(['p', gid(1), 'conversations'], 'old');
    queryClient.setQueryData(['projects'], 'list');

    await selectProject(gid(2));

    expect(getSession().projectId).toBe(gid(2));
    expect(oldStream.signal.aborted).toBe(true);
    expect(otherWork.signal.aborted).toBe(false);
    expect(inFlightCount()).toBe(1);
    expect(queryClient.getQueryData(['p', gid(1), 'conversations'])).toBeUndefined();
    expect(queryClient.getQueryData(['projects'])).toBe('list');
    expect(fake.values.get(wsKey(SECURE_KEYS.projectSelected))).toBe(gid(2));
  });

  it('is a no-op for the current project and rejects invalid ids', async () => {
    setSession({ projectId: gid(3) });
    queryClient.setQueryData(['p', gid(3), 'conversations'], 'keep');
    await selectProject(gid(3));
    expect(queryClient.getQueryData(['p', gid(3), 'conversations'])).toBe('keep');
    await expect(selectProject('7')).rejects.toThrow();
  });
});

afterAll(() => queryClient.clear());
