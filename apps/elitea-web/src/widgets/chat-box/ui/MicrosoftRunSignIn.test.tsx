/**
 * A run paused on a Microsoft credential, from the card to the continuation: the person signs in,
 * and the run goes on with the token under the key it looks it up by. The credential is in the
 * chat's project or in the person's own project.
 */
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { buildAuthorizationActions } from '@/entities/message';
import { ChatContinue } from '@/features/chat-messages';
import type { ChatContinueProps } from '@/features/chat-messages';
import { getAllTokens, getExecutionTokens } from '@/features/mcps';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { server } from '../../../test/setup';
import { buildChatBoxContinuationProps } from './ChatBoxContinuation';
import { resumeMcpAuthorization } from './hooks/useChatBoxHandlers.authorization';
import type { ChatBoxHandlerDeps } from './hooks/useChatBoxHandlers.helpers';

const BASE = '/api/v2';
const CHAT_PROJECT = '00000007-0000-4000-8001-000000000000';
const OWN_PROJECT = '00000009-0000-4000-8001-000000000000';
const CREDENTIAL = '5b0f4a42-0f0f-4c1f-9c55-0a7d8f1a2b3c';
const AUTHORITY = 'https://login.microsoftonline.com/tenant-1';
const RUN_KEY = `${CREDENTIAL}:${AUTHORITY}`;

/** What the worker's requirement looks like when the run pauses. */
const PAUSE = {
  guardrail_type: 'mcp_auth',
  interrupt_id: 'auth-1',
  available_actions: ['authorize', 'skip'],
  tool_name: 'list_messages',
  toolkit_name: 'mail',
  toolkit_type: 'outlook',
  server_url: 'https://graph.microsoft.com',
  resource_metadata: {
    authorization_servers: [AUTHORITY],
    configuration_uuid: CREDENTIAL,
    provided_settings: { mcp_client_id: 'client' },
  },
};

let popup: { location: { href: string }; close: () => void };

function serveSignIn(credentialProject: string): { readonly redeemedIn: () => unknown } {
  let redeemedIn: unknown;
  server.use(
    http.get(`${BASE}/social/author`, () => HttpResponse.json({ id: '1', personal_project_id: OWN_PROJECT })),
    http.post(`${BASE}/microsoft_login\\:start`, async ({ request }) => {
      const body = (await request.json()) as { readonly project_id: string };
      if (body.project_id !== credentialProject) {
        return HttpResponse.json({ error: 'not found', code: 'credential_not_found' }, { status: 404 });
      }
      return HttpResponse.json({
        // Entra's address need not spell the authority as the run does: the run's own key wins.
        authorization_url: 'https://login.microsoftonline.com/Tenant-1/oauth2/v2.0/authorize?state=state-1',
        state: 'state-1',
        expires_at: new Date(Date.now() + 600_000).toISOString(),
        app: 'custom',
        handoff_ttl_seconds: 60,
        channel_name: 'elitea-microsoft-login',
      });
    }),
    http.post(`${BASE}/microsoft_login\\:redeem`, async ({ request }) => {
      redeemedIn = ((await request.json()) as { readonly project_id: string }).project_id;
      return HttpResponse.json({
        access_token: 'access-token-1',
        token_type: 'Bearer',
        expires_at: new Date(Date.now() + 3_600_000).toISOString(),
        expires_in: 3600,
        scope: ['Mail.Read'],
        credential_id: CREDENTIAL,
        credential_type: 'outlook',
        app: 'custom',
        tenant_id: 'tenant-1',
        account_name: 'Ada Lovelace',
      });
    }),
  );
  return { redeemedIn: () => redeemedIn };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  window.sessionStorage.clear();
  popup = { location: { href: '' }, close: () => undefined };
  vi.spyOn(window, 'open').mockReturnValue(popup as unknown as Window);
});

afterEach(() => {
  resetGeneratedClient();
  vi.restoreAllMocks();
});

describe('a run paused on a Microsoft credential', () => {
  it.each([
    ['the project of the chat', CHAT_PROJECT],
    ['the personal project of the person', OWN_PROJECT],
  ])('goes on with the token under its own key, for a credential in %s', async (_where, credentialProject) => {
    const signIn = serveSignIn(credentialProject);
    const [action] = buildAuthorizationActions(PAUSE, '', new Date().toISOString());
    const continueStreamedExecution = vi.fn<(params: { readonly body: unknown }) => Promise<{ started: boolean }>>().mockResolvedValue({ started: true });
    const deps = {
      projectId: CHAT_PROJECT,
      conversationUuid: 'conversation-1',
      chatHistory: [{ id: 'message-1', threadId: 'thread-1', toolActions: [action] }],
      setChatHistory: vi.fn(),
      setStreamingInfo: vi.fn(),
      sessionDeclinedMcpServersRef: { current: new Map() },
      getMcpTokens: getAllTokens,
      continueStreamedExecution,
    } as unknown as ChatBoxHandlerDeps;
    const resume = vi.fn(() => { void resumeMcpAuthorization(deps, 'message-1', 'authorize', 'auth-1'); });
    const { renderAuthModal } = buildChatBoxContinuationProps(
      { onHitlResume: vi.fn(), onContinueMcpExecution: resume, onContinueTokenLimitExecution: vi.fn() },
      CHAT_PROJECT,
    );
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderWithTheme(
      <QueryClientProvider client={client}>
        <ChatContinue
          authRequired
          authRequiredAction={action as unknown as NonNullable<ChatContinueProps['authRequiredAction']>}
          onAuthSuccess={resume}
          renderAuthModal={renderAuthModal}
        />
      </QueryClientProvider>,
    );

    fireEvent.click(screen.getByTestId('toolkit-authorization-authorize-button'));
    // The person's own project is known before the click that starts the sign-in.
    await waitFor(() => expect(client.isFetching()).toBe(0));
    fireEvent.click(screen.getByTestId('microsoft-login-button'));
    await waitFor(() => expect(popup.location.href).toContain('login.microsoftonline.com'));
    expect(resume).not.toHaveBeenCalled();
    window.dispatchEvent(new MessageEvent('message', {
      data: { type: 'elitea:microsoft-login', state: 'state-1', handoff: 'handoff-1' },
      origin: window.location.origin,
    }));

    await waitFor(() => expect(continueStreamedExecution).toHaveBeenCalledTimes(1));
    expect(signIn.redeemedIn()).toBe(credentialProject);
    const body = continueStreamedExecution.mock.calls[0]?.[0].body as { readonly mcp_tokens: Record<string, { readonly access_token: string }> };
    expect(Object.keys(body.mcp_tokens)).toEqual([RUN_KEY]);
    expect(body.mcp_tokens[RUN_KEY]?.access_token).toBe('access-token-1');
    // The next turn of this chat sends it too; a run of another project does not.
    expect(Object.keys(await getExecutionTokens(CHAT_PROJECT))).toEqual([RUN_KEY]);
    if (credentialProject !== CHAT_PROJECT) expect(await getExecutionTokens(OWN_PROJECT)).toEqual({});
  });
});
