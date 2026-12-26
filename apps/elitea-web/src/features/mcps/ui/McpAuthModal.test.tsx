/**
 * §6.2 discipline: no `vi.mock()` of application modules (R-M1). `Authorize`
 * drives the REAL `startMcpAuthFlow` (`../lib/oauthFlow`, already covered
 * end-to-end by `oauthFlow.test.ts`); the only stub here is the actual
 * browser global `window.open`, plus MSW for the network boundary and a
 * real `postMessage` to resolve the popup — same technique as
 * `oauthFlow.test.ts`'s header explains in full.
 */
import type { ReactElement } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { renderWithTheme as renderWithThemeImpl, spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';

import { server } from '../../../test/setup';
import { getSavedCredentials } from '../lib/storage';

import { McpAuthModal } from './McpAuthModal';

/**
 * A13: `McpAuthModal` renders `OAuthFormFields`, whose Client Secret field
 * is now `SecretField` (`useSecretFieldOptions()`) — every render needs a
 * `QueryClient` in context. No persisted project is written in this file,
 * so both of that hook's queries stay `enabled: false` (same reasoning
 * `OAuthFormFields.test.tsx`'s own non-secret-picker tests rely on) — this
 * wrapper exists purely to satisfy the hook's `useQuery` context requirement,
 * not to serve real data.
 */
function renderWithTheme(ui: ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrap = (node: ReactElement) => <QueryClientProvider client={client}>{node}</QueryClientProvider>;
  const result = renderWithThemeImpl(wrap(ui));
  return { ...result, rerender: (next: ReactElement) => result.rerender(wrap(next)) };
}

interface FakePopup {
  closed: boolean;
  close: () => void;
  location: { href: string };
  document: { body: { style: { cssText: string }; appendChild: (node: unknown) => void }; createElement: (tag: string) => { style: Record<string, unknown>; textContent: string } };
}

function stubPopup(): FakePopup {
  const popup: FakePopup = {
    closed: false,
    close: () => {
      popup.closed = true;
    },
    location: { href: '' },
    document: { body: { style: { cssText: '' }, appendChild: () => {} }, createElement: () => ({ style: {}, textContent: '' }) },
  };
  vi.spyOn(window, 'open').mockReturnValue(popup as unknown as Window);
  return popup;
}

function stateFromPopupUrl(popup: FakePopup): string {
  const url = new URL(popup.location.href);
  const state = url.searchParams.get('state');
  if (!state) throw new Error(`popup never navigated to an authorize URL (got "${popup.location.href}")`);
  return state;
}

function deliverAuthResult(result: { code?: string; error?: string; error_description?: string }, state: string): void {
  window.dispatchEvent(new MessageEvent('message', { origin: window.location.origin, data: { type: 'mcp-auth-result', state, ...result } }));
}

afterEach(() => {
  window.sessionStorage.clear();
  resetGeneratedClient();
  vi.restoreAllMocks();
});

function baseProps(overrides: Partial<Parameters<typeof McpAuthModal>[0]> = {}) {
  return {
    serverUrl: 'https://mcp.example.com',
    projectId: '00000001-0000-4000-8001-000000000000',
    mcpAuthMetadata: {
      authServers: ['https://as.example.com'],
      oauthAuthorizationServer: { authorization_endpoint: 'https://as.example.com/authorize', token_endpoint: 'https://as.example.com/token', registration_endpoint: 'https://as.example.com/register' },
    },
    open: true,
    onClose: vi.fn(),
    onCancel: vi.fn(),
    ...overrides,
  };
}

describe('McpAuthModal', () => {
  it('uses configured consent scopes instead of replacing them with resource scopes', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    const user = userEvent.setup();
    const popup = stubPopup();
    renderWithTheme(
      <McpAuthModal
        {...baseProps({
          mcpAuthMetadata: {
            authServers: ['https://as.example.com'],
            oauthAuthorizationServer: {
              authorization_endpoint: 'https://as.example.com/authorize',
              token_endpoint: 'https://as.example.com/token',
              code_challenge_methods_supported: ['S256'],
            },
            providedSettings: { mcp_client_id: 'configured-client', scopes: ['records.read', 'offline_access'] },
            resourceScopes: ['records.read'],
          },
        })}
      />,
    );
    expect(screen.getByPlaceholderText('Enter OAuth scopes (space-separated)')).toHaveValue('records.read offline_access');
    await user.click(screen.getByRole('button', { name: 'Authorize' }));
    await waitFor(() => expect(popup.location.href).toContain('https://as.example.com/authorize?'));
    expect(new URL(popup.location.href).searchParams.get('scope')).toBe('records.read offline_access');
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
  });

  it('DCR-capable server: no client-id/secret fields shown, Authorize is enabled', () => {
    renderWithTheme(<McpAuthModal {...baseProps()} />);
    expect(screen.queryByLabelText(/Client ID/i)).not.toBeInTheDocument();
    expect(screen.queryByLabelText(/Client Secret/i)).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Authorize' })).toBeEnabled();
  });

  it('a server needing a pre-registered secret shows both fields and disables Authorize until filled', async () => {
    const user = userEvent.setup();
    renderWithTheme(
      <McpAuthModal
        {...baseProps({
          mcpAuthMetadata: {
            authServers: ['https://as.example.com'],
            oauthAuthorizationServer: {
              authorization_endpoint: 'https://as.example.com/authorize',
              token_endpoint: 'https://as.example.com/token',
              token_endpoint_auth_methods_supported: ['client_secret_post'],
            },
          },
        })}
      />,
    );

    expect(screen.getByRole('button', { name: 'Authorize' })).toBeDisabled();
    await user.type(screen.getByLabelText(/Client ID/i), 'my-client-id');
    await user.type(screen.getByLabelText(/Client Secret/i), 'my-secret');
    expect(screen.getByRole('button', { name: 'Authorize' })).toBeEnabled();
  });

  // #6689: Asana v2 / Box advertise PKCE (S256) but accept only confidential,
  // self-registered clients and offer no automatic registration (the live
  // api.box.com metadata has no registration_endpoint). PKCE must not hide
  // the Client Secret field. `undefined` methods is RFC 8414's default
  // (`client_secret_basic`), not a public-client declaration.
  it.each([
    ['Asana v2 (PKCE, confidential only, no registration)', ['client_secret_basic', 'client_secret_post'], undefined],
    ['Box (PKCE, confidential only, no registration)', ['client_secret_post'], undefined],
    ['a server that omits its token auth methods and has no registration', undefined, undefined],
  ])('%s shows Client ID and Client Secret and requires both', async (_name, authMethods, registrationEndpoint) => {
    const user = userEvent.setup();
    renderWithTheme(
      <McpAuthModal
        {...baseProps({
          mcpAuthMetadata: {
            authServers: ['https://app.asana.com'],
            oauthAuthorizationServer: {
              authorization_endpoint: 'https://app.asana.com/-/oauth_authorize',
              token_endpoint: 'https://app.asana.com/-/oauth_token',
              code_challenge_methods_supported: ['S256'],
              ...(authMethods ? { token_endpoint_auth_methods_supported: authMethods } : {}),
              ...(registrationEndpoint ? { registration_endpoint: registrationEndpoint } : {}),
            },
          },
        })}
      />,
    );

    expect(screen.getByLabelText(/Client ID/i)).toBeInTheDocument();
    expect(screen.getByLabelText(/Client Secret/i)).toBeInTheDocument();
    expect(screen.getByText(/requires a pre-registered OAuth application/i)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Authorize' })).toBeDisabled();
    await user.type(screen.getByLabelText(/Client ID/i), 'asana-app');
    expect(screen.getByRole('button', { name: 'Authorize' })).toBeDisabled();
    await user.type(screen.getByLabelText(/Client Secret/i), 'asana-secret');
    expect(screen.getByRole('button', { name: 'Authorize' })).toBeEnabled();
  });

  // Live metadata, 2026-10-03: Miro, Aha! and Figma list only confidential
  // token auth methods but offer automatic registration, whose response
  // carries the secret (EL-5697). They must stay on the DCR flow with no
  // client fields (#4472), not be asked for a Client ID and Client Secret.
  it.each([
    ['Miro', 'https://mcp.miro.com', ['client_secret_post', 'client_secret_basic']],
    ['Aha!', 'https://secure.aha.io', ['client_secret_post']],
    ['Figma', 'https://api.figma.com', ['client_secret_basic', 'client_secret_post']],
  ])('%s (registration endpoint, confidential methods only) uses automatic registration with no client fields', (_name, issuer, authMethods) => {
    renderWithTheme(
      <McpAuthModal
        {...baseProps({
          mcpAuthMetadata: {
            authServers: [issuer],
            oauthAuthorizationServer: {
              issuer,
              authorization_endpoint: `${issuer}/authorize`,
              token_endpoint: `${issuer}/token`,
              registration_endpoint: `${issuer}/register`,
              code_challenge_methods_supported: ['S256'],
              token_endpoint_auth_methods_supported: authMethods,
            },
          },
        })}
      />,
    );
    expect(screen.queryByLabelText(/Client ID/i)).not.toBeInTheDocument();
    expect(screen.queryByLabelText(/Client Secret/i)).not.toBeInTheDocument();
    expect(screen.getByText(/Supports automatic client registration/i)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Authorize' })).toBeEnabled();
  });

  it('an operator-supplied client id with no declared token auth methods is not asked for a secret', () => {
    renderWithTheme(
      <McpAuthModal
        {...baseProps({
          mcpAuthMetadata: {
            authServers: ['https://as.example.com'],
            oauthAuthorizationServer: {
              authorization_endpoint: 'https://as.example.com/authorize',
              token_endpoint: 'https://as.example.com/token',
              code_challenge_methods_supported: ['S256'],
            },
            providedSettings: { mcp_client_id: 'operator-client' },
          },
        })}
      />,
    );
    expect(screen.queryByLabelText(/Client Secret/i)).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Authorize' })).toBeEnabled();
  });

  it('a PKCE public client (token auth method "none") needs no Client Secret', () => {
    renderWithTheme(
      <McpAuthModal
        {...baseProps({
          mcpAuthMetadata: {
            authServers: ['https://as.example.com'],
            oauthAuthorizationServer: {
              authorization_endpoint: 'https://as.example.com/authorize',
              token_endpoint: 'https://as.example.com/token',
              code_challenge_methods_supported: ['S256'],
              token_endpoint_auth_methods_supported: ['none'],
            },
          },
        })}
      />,
    );
    expect(screen.getByLabelText(/Client ID/i)).toBeInTheDocument();
    expect(screen.queryByLabelText(/Client Secret/i)).not.toBeInTheDocument();
  });

  it('a Stripe-shaped server with automatic registration asks for no client credentials', () => {
    renderWithTheme(
      <McpAuthModal
        {...baseProps({
          mcpAuthMetadata: {
            authServers: ['https://access.stripe.com/mcp'],
            oauthAuthorizationServer: {
              authorization_endpoint: 'https://access.stripe.com/mcp/oauth2/authorize',
              token_endpoint: 'https://access.stripe.com/mcp/oauth2/token',
              registration_endpoint: 'https://access.stripe.com/mcp/oauth2/register',
              code_challenge_methods_supported: ['S256'],
              token_endpoint_auth_methods_supported: ['none'],
            },
          },
        })}
      />,
    );
    expect(screen.queryByLabelText(/Client ID/i)).not.toBeInTheDocument();
    expect(screen.queryByLabelText(/Client Secret/i)).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Authorize' })).toBeEnabled();
  });

  it('clicking Authorize drives the real OAuth popup flow end-to-end, then shows success and closes', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    const user = userEvent.setup();
    const popup = stubPopup();
    let exchangeBody: unknown;
    server.use(
      http.post('*/api/v2/elitea_core/mcp_dcr_proxy/00000001-0000-4000-8001-000000000000', () => HttpResponse.json({ client_id: 'dcr-client' })),
      http.post('*/api/v2/elitea_core/mcp_oauth_proxy/00000001-0000-4000-8001-000000000000', async ({ request }) => {
        exchangeBody = await request.json();
        return HttpResponse.json({ access_token: 'issued-token' });
      }),
    );
    const onClose = vi.fn();
    renderWithTheme(<McpAuthModal {...baseProps({ onClose })} />);

    await user.click(screen.getByRole('button', { name: 'Authorize' }));
    await waitFor(() => expect(popup.location.href).toContain('https://as.example.com/authorize?'));
    deliverAuthResult({ code: 'real-auth-code' }, stateFromPopupUrl(popup));

    expect(getComputedStyle(await screen.findByText(/Authorization successful/i)).marginTop).toBe(spacingStep(2));
    expect(exchangeBody).toMatchObject({ code: 'real-auth-code', client_id: 'dcr-client' });
  });

  it('shows the rejection message inline when the OAuth provider reports an error, without closing', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    const user = userEvent.setup();
    const popup = stubPopup();
    server.use(http.post('*/api/v2/elitea_core/mcp_dcr_proxy/00000001-0000-4000-8001-000000000000', () => HttpResponse.json({ client_id: 'dcr-client' })));
    const onClose = vi.fn();
    renderWithTheme(<McpAuthModal {...baseProps({ onClose })} />);

    await user.click(screen.getByRole('button', { name: 'Authorize' }));
    await waitFor(() => expect(popup.location.href).toContain('https://as.example.com/authorize?'));
    deliverAuthResult({ error: 'Authorization cancelled by user' }, stateFromPopupUrl(popup));

    expect(getComputedStyle(await screen.findByText('Authorization cancelled by user')).marginTop).toBe(spacingStep(2));
    expect(onClose).not.toHaveBeenCalled();
  });

  it('shows POPUP_BLOCKED inline when window.open returns null', async () => {
    vi.spyOn(window, 'open').mockReturnValue(null);
    const user = userEvent.setup();
    renderWithTheme(<McpAuthModal {...baseProps()} />);

    await user.click(screen.getByRole('button', { name: 'Authorize' }));
    expect(await screen.findByText(/Popup blocked/i)).toBeInTheDocument();
  });

  it('checking "remember credentials" persists the entered credentials on success', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    const user = userEvent.setup();
    const popup = stubPopup();
    server.use(http.post('*/api/v2/elitea_core/mcp_oauth_proxy/00000001-0000-4000-8001-000000000000', () => HttpResponse.json({ access_token: 'tok' })));

    renderWithTheme(
      <McpAuthModal
        {...baseProps({
          mcpAuthMetadata: {
            authServers: ['https://as.example.com'],
            oauthAuthorizationServer: { authorization_endpoint: 'https://as.example.com/authorize', token_endpoint: 'https://as.example.com/token', token_endpoint_auth_methods_supported: ['client_secret_post'] },
          },
        })}
      />,
    );

    await user.type(screen.getByLabelText(/Client ID/i), 'saved-id');
    await user.type(screen.getByLabelText(/Client Secret/i), 'saved-secret');
    await user.click(screen.getByRole('checkbox'));
    await user.click(screen.getByRole('button', { name: 'Authorize' }));

    await waitFor(() => expect(popup.location.href).toContain('https://as.example.com/authorize?'));
    deliverAuthResult({ code: 'auth-code' }, stateFromPopupUrl(popup));

    await waitFor(() => expect(getSavedCredentials('https://mcp.example.com')).toEqual({ client_id: 'saved-id', client_secret: 'saved-secret' }));
  });

  it('Cancel calls onCancel (no popup opened yet — exercises the null-authWindowRef guard)', async () => {
    const user = userEvent.setup();
    const onCancel = vi.fn();
    renderWithTheme(<McpAuthModal {...baseProps({ onCancel })} />);

    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(onCancel).toHaveBeenCalledTimes(1);
  });

  it('Cancel after Authorize closes the still-open popup window', async () => {
    configureGeneratedClient({ baseUrl: '/api/v2' });
    const user = userEvent.setup();
    const popup = stubPopup();
    const closeSpy = vi.spyOn(popup, 'close');
    server.use(http.post('*/api/v2/elitea_core/mcp_dcr_proxy/00000001-0000-4000-8001-000000000000', () => HttpResponse.json({ client_id: 'dcr-client' })));
    const onCancel = vi.fn();
    renderWithTheme(<McpAuthModal {...baseProps({ onCancel })} />);

    await user.click(screen.getByRole('button', { name: 'Authorize' }));
    await waitFor(() => expect(popup.location.href).toContain('https://as.example.com/authorize?'));

    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(closeSpy).toHaveBeenCalledTimes(1);
    expect(onCancel).toHaveBeenCalledTimes(1);
  });

  it('an overridden title renders instead of the default "MCP Authorization"', () => {
    renderWithTheme(<McpAuthModal {...baseProps({ title: 'Configuration OAuth' })} />);
    expect(screen.getByText('Configuration OAuth')).toBeInTheDocument();
    expect(screen.queryByText('MCP Authorization')).not.toBeInTheDocument();
  });

  it('re-derives the scope field when the modal is re-targeted at a different resource while it stays open', () => {
    const { rerender } = renderWithTheme(
      <McpAuthModal
        {...baseProps({
          mcpAuthMetadata: {
            authServers: ['https://as.example.com'],
            oauthAuthorizationServer: { authorization_endpoint: 'https://as.example.com/authorize', token_endpoint: 'https://as.example.com/token' },
            resourceScopes: ['repo:read'],
          },
        })}
      />,
    );
    // Not `getByLabelText` — the label wraps an `InfoTooltip` info button
    // whenever `availableScopes` is non-empty, and that button inherits the
    // same implicit label text (a pre-existing `OAuthFormFields` quirk,
    // out of this fix's scope), which would make the query ambiguous.
    expect(screen.getByPlaceholderText('Enter OAuth scopes (space-separated)')).toHaveValue('repo:read');

    // Same `open`/`serverUrl` (this modal instance never unmounts) but a
    // NEW `mcpAuthMetadata` for a different resource's scopes — regression
    // guard for the effect that must re-run and re-derive `scope`, not
    // keep showing the previous resource's value.
    rerender(
      <McpAuthModal
        {...baseProps({
          mcpAuthMetadata: {
            authServers: ['https://as.example.com'],
            oauthAuthorizationServer: { authorization_endpoint: 'https://as.example.com/authorize', token_endpoint: 'https://as.example.com/token' },
            resourceScopes: ['issues:write'],
          },
        })}
      />,
    );
    expect(screen.getByPlaceholderText('Enter OAuth scopes (space-separated)')).toHaveValue('issues:write');
  });

  it('keeps two steps under the description and paints the server line in the text role', () => {
    renderWithTheme(<McpAuthModal {...baseProps()} />);
    expect(getComputedStyle(screen.getByText(/requires OAuth authorization/)).marginBottom).toBe(spacingStep(2));
    expect(rulesOf(screen.getByText('Server:'))).toContain('color: var(--el-palette-role-text)');
  });
});
