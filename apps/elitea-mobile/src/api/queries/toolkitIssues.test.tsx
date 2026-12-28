import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen } from '@testing-library/react-native';

import { fetchCredentialIssues, mergeToolkitIssues, toolkitRefs } from '@/api/queries/toolkitIssues';
import { ParticipantsSheet } from '@/features/chat/ParticipantsSheet';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { FAKE_ORIGIN, fakeServer } from '@/test/fakeServer';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
jest.mock('@/api/queries/agents', () => ({ useAgents: () => ({ data: [], isPending: false }), fetchAgentVersion: jest.fn() }));
jest.mock('@/api/queries/participants', () => ({
  ...jest.requireActual('@/api/queries/participants'),
  useParticipantCandidates: () => ({ data: null }),
}));
jest.mock('@/api/queries/conversationSkills', () => ({
  ...jest.requireActual('@/api/queries/conversationSkills'),
  useConversationSkills: () => ({ data: null, refetch: jest.fn() }),
  useConversationModelSkills: () => ({ data: null }),
  useProjectSkills: () => ({ data: null }),
}));

const JIRA = { id: gid(5), entity_name: 'toolkit', entity_meta: { id: gid(31), project_id: gid(7) }, meta: { name: 'Jira' } };
const GITHUB = { id: gid(6), entity_name: 'toolkit', entity_meta: { id: gid(32) }, meta: { name: 'GitHub' } };
const LEFT_OUT = {
  items: [{ kind: 'toolkit', name: 'Jira', type: 'jira', reason_code: 'toolkit.credential_unavailable', reason: 'The credential of this toolkit was deleted.' }],
};

beforeEach(() => {
  __resetSessionForTests();
  setSession({ serverOrigin: FAKE_ORIGIN, projectId: gid(7) });
  setCredential({ kind: 'pat', token: 't' });
});

describe('why an attached toolkit cannot run (#4010)', () => {
  it('names a toolkit whose credential is gone, and not one whose credential exists', async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/tool/prompt_lib/${gid(7)}/${gid(31)}`, { status: 200, body: { id: gid(31), name: 'Jira', type: 'jira', settings: { jira_configuration: { elitea_title: 'old-jira', private: false } } } });
    server.on('GET', `/elitea_core/tool/prompt_lib/${gid(7)}/${gid(32)}`, { status: 200, body: { id: gid(32), name: 'GitHub', type: 'github', settings: { github_configuration: { elitea_title: 'gh', private: false } } } });
    server.on('GET', `/configurations/configurations/${gid(7)}`, { status: 200, body: { items: [{ elitea_title: 'gh' }], total: 1, shared: { items: [], total: 0 } } });
    const refs = toolkitRefs([JIRA, GITHUB] as never, gid(7));
    const issues = await fetchCredentialIssues(refs, null, server.client);
    expect([...issues]).toEqual([[gid(5), 'Credential old-jira is not found.']]);
    // One title read for the project, both toolkits checked against it.
    expect(server.requests.filter((r) => r.url.pathname.includes('/configurations/')).length).toBe(1);
  });

  it('marks nothing when the credential read fails (no evidence)', async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/tool/prompt_lib/${gid(7)}/${gid(31)}`, { status: 200, body: { settings: { jira_configuration: { elitea_title: 'old-jira' } } } });
    server.on('GET', `/configurations/configurations/${gid(7)}`, { status: 500, body: {} });
    expect((await fetchCredentialIssues(toolkitRefs([JIRA] as never, gid(7)), null, server.client)).size).toBe(0);
  });

  it('prefers the reason the newest answer gave', async () => {
    const merged = mergeToolkitIssues([JIRA, GITHUB] as never, LEFT_OUT, new Map([[gid(5), 'Credential old-jira is not found.'], [gid(6), 'Credential gh is not found.']]));
    expect([...merged]).toEqual([
      [gid(5), 'The credential of this toolkit was deleted.'],
      [gid(6), 'Credential gh is not found.'],
    ]);
  });

  it('shows the reason under the toolkit row of the participants sheet', async () => {
    await render(
      <QueryClientProvider client={new QueryClient()}>
      <ParticipantsSheet
        visible
        onClose={() => {}}
        projectId={gid(7)}
        conversationId={gid(3)}
        participants={[JIRA, GITHUB] as never}
        toolkitIssues={new Map([[gid(5), 'The credential of this toolkit was deleted.']])}
        selfUserId={gid(9)}
        offline
        onChanged={() => {}}
      />
      </QueryClientProvider>,
    );
    expect(screen.getByTestId(`toolkit-issue-${gid(5)}`)).toBeTruthy();
    expect(screen.getByText('The credential of this toolkit was deleted.')).toBeTruthy();
    expect(screen.queryByTestId('toolkit-issue-6')).toBeNull();
  });
});
