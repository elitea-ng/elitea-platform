import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';

import type { McpConnectionState } from '@/entities/mcp';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { server } from '../../../test/setup';
import { renderWithMcpProviders } from '../__tests__/renderWithMcpProviders';
import { getAccessToken, setAccessToken } from '../lib/storage';

import { McpConnectionGate } from './McpConnectionGate';

const URL = 'https://mcp.example.com/mcp';
const remoteMcp = { id: '00000007-0000-4000-8001-000000000000', type: 'mcp', name: 'Context7', settings: { url: URL } };

function Probe({ state }: { readonly state: McpConnectionState }) {
  return (
    <div>
      <span data-testid="connected">{String(state.isConnected)}</span>
      {state.loginAction}
      {state.logoutAction}
    </div>
  );
}

afterEach(() => {
  window.sessionStorage.clear();
  resetGeneratedClient();
});

describe('McpConnectionGate (issues 3959, 3961)', () => {
  it('offers Log in, and no Log out, for an MCP this browser is not connected to', () => {
    renderWithMcpProviders(<McpConnectionGate mcp={remoteMcp} projectId={'00000005-0000-4000-8001-000000000000'}>{(state) => <Probe state={state} />}</McpConnectionGate>);

    expect(screen.getByTestId('connected')).toHaveTextContent('false');
    expect(screen.getByRole('button', { name: 'Log in' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Log out' })).not.toBeInTheDocument();
  });

  it('reports a stored grant as connected, with Log out and no Log in', () => {
    setAccessToken(URL, 'tok', 3600, undefined, undefined, undefined);
    renderWithMcpProviders(<McpConnectionGate mcp={remoteMcp} projectId={'00000005-0000-4000-8001-000000000000'}>{(state) => <Probe state={state} />}</McpConnectionGate>);

    expect(screen.getByTestId('connected')).toHaveTextContent('true');
    expect(screen.getByRole('button', { name: 'Log out' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Log in' })).not.toBeInTheDocument();
  });

  it('Log in loads the tools of an MCP that needs no login and marks it connected', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    let syncedUrl: unknown;
    server.use(
      http.post('*/api/v2/elitea_core/mcp_sync_tools/prompt_lib/00000005-0000-4000-8001-000000000000', async ({ request }) => {
        syncedUrl = ((await request.json()) as { url?: unknown }).url;
        return HttpResponse.json({ success: true, tools: [{ name: 'resolve-library-id' }] });
      }),
    );
    const user = userEvent.setup();
    renderWithMcpProviders(<McpConnectionGate mcp={remoteMcp} projectId={'00000005-0000-4000-8001-000000000000'}>{(state) => <Probe state={state} />}</McpConnectionGate>);

    await user.click(screen.getByRole('button', { name: 'Log in' }));

    await waitFor(() => expect(screen.getByTestId('connected')).toHaveTextContent('true'));
    expect(syncedUrl).toBe(URL);
    expect(getAccessToken(URL)).not.toBeNull();
    expect(screen.getByRole('button', { name: 'Log out' })).toBeInTheDocument();
  });

  it('says why when Log in cannot reach the server', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    server.use(http.post('*/api/v2/elitea_core/mcp_sync_tools/prompt_lib/00000005-0000-4000-8001-000000000000', () => HttpResponse.json({ success: false, error: 'connection refused' })));
    const user = userEvent.setup();
    renderWithMcpProviders(<McpConnectionGate mcp={remoteMcp} projectId={'00000005-0000-4000-8001-000000000000'}>{(state) => <Probe state={state} />}</McpConnectionGate>);

    await user.click(screen.getByRole('button', { name: 'Log in' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('Could not connect to the MCP server:');
    expect(screen.getByTestId('connected')).toHaveTextContent('false');
  });

  it('renders the link form of Log in for a sentence', () => {
    renderWithMcpProviders(
      <McpConnectionGate mcp={remoteMcp} projectId={'00000005-0000-4000-8001-000000000000'} variant="link">
        {(state) => <Probe state={state} />}
      </McpConnectionGate>,
    );

    expect(screen.getByRole('button', { name: 'Log in.' })).toBeInTheDocument();
  });

  it('keys a pre-built MCP by its type', () => {
    setAccessToken(undefined, 'tok', 3600, undefined, undefined, undefined, {}, 'mcp_github');
    renderWithMcpProviders(
      <McpConnectionGate mcp={{ id: '00000008-0000-4000-8001-000000000000', type: 'mcp_github', name: 'GitHub' }}>{(state) => <Probe state={state} />}</McpConnectionGate>,
    );

    expect(screen.getByTestId('connected')).toHaveTextContent('true');
  });
});
