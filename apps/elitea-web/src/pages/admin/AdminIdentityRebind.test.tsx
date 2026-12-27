/**
 * The re-bind of accounts after an identity provider's issuer changed (#2624):
 * the offer in the note after the save, the per-provider action for the
 * accounts with no binding or those of the environment provider, and the
 * refusal of a caller who is not a super admin.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AdminIdentityProvidersEditor } from './AdminIdentityProvidersEditor';
import { confirmDangerousAction } from './__tests__/dangerousDialog';
import { renderAdminRoute } from './__tests__/testRouter';

const PROVIDERS = [
  {
    key: 'corporate',
    kind: 'oidc' as const,
    display_name: 'Corporate SSO',
    enabled: true,
    revision: 3,
    secret: '******',
    oidc: {
      issuer: 'https://idp.example.com',
      client_id: 'elitea',
      redirect_uri: 'https://elitea.example.com/auth/oidc/callback',
      scopes: ['openid', 'profile', 'email'],
      require_email_verified: false,
    },
  },
];

let rebinds: { url: string; body: Record<string, unknown> }[] = [];

function serve(rebindResponse: () => Response = () => HttpResponse.json({ provider_key: 'corporate', issuer: 'https://idp.example.com', rebound: 4 })): void {
  server.use(
    http.get('*/admin/identity_providers/administration', () => HttpResponse.json({ providers: PROVIDERS, total: 1 })),
    http.put('*/admin/identity_providers/administration/*', () =>
      HttpResponse.json({ key: 'corporate', kind: 'oidc', display_name: 'Corporate SSO', previous_issuer: 'https://old-idp.example.com' }),
    ),
    http.post('*/admin/identity_providers/administration/*/rebind', async ({ request }) => {
      rebinds.push({ url: request.url, body: (await request.json()) as Record<string, unknown> });
      return rebindResponse();
    }),
  );
}

beforeEach(() => {
  rebinds = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('Authentication › re-bind accounts (#2624)', () => {
  it('offers the re-bind after an issuer change, states the risk, and sends the previous issuer with the reason', async () => {
    serve();
    const user = userEvent.setup();
    renderAdminRoute(<AdminIdentityProvidersEditor />);
    await user.click(await screen.findByRole('button', { name: /^Edit:/ }));
    await user.click(screen.getByTestId('identity-provider-save'));
    await confirmDangerousAction(user, 'corporate');

    await user.click(await screen.findByRole('button', { name: 'Re-bind accounts from https://old-idp.example.com' }));
    const dialog = await screen.findByTestId('admin-dangerous-dialog');
    expect(dialog).toHaveTextContent('The new issuer can then sign in to every one of those accounts');
    expect(dialog).toHaveTextContent('https://old-idp.example.com');
    await confirmDangerousAction(user, 'corporate');

    await waitFor(() => expect(rebinds).toHaveLength(1));
    expect(rebinds[0]?.url).toContain('/admin/identity_providers/administration/corporate/rebind');
    expect(rebinds[0]?.body).toEqual({ from_issuer: 'https://old-idp.example.com', reason_code: 'incident', reason: 'ticket 42' });
    expect(await screen.findByTestId('admin-identity-providers-rebound')).toHaveTextContent('4 accounts were moved onto the issuer https://idp.example.com.');
    expect(screen.queryByTestId('admin-identity-providers-rebind-note')).not.toBeInTheDocument();
  });

  it('binds the accounts that have no binding, from the provider row', async () => {
    serve();
    const user = userEvent.setup();
    renderAdminRoute(<AdminIdentityProvidersEditor />);
    await user.click(await screen.findByTestId('admin-identity-providers-rebind-corporate'));
    await user.click(screen.getByTestId('admin-identity-rebind-unbound').querySelector('input') as HTMLElement);
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    await confirmDangerousAction(user, 'corporate');

    await waitFor(() => expect(rebinds).toHaveLength(1));
    expect(rebinds[0]?.body).toEqual({ from_unbound: true, reason_code: 'incident', reason: 'ticket 42' });
  });

  it('moves the accounts of the environment provider, with the issuer typed by the operator', async () => {
    serve();
    const user = userEvent.setup();
    renderAdminRoute(<AdminIdentityProvidersEditor />);
    await user.click(await screen.findByTestId('admin-identity-providers-rebind-corporate'));
    await user.click(screen.getByTestId('admin-identity-rebind-environment').querySelector('input') as HTMLElement);
    const next = screen.getByRole('button', { name: 'Continue' });
    expect(next).toBeDisabled();
    await user.type(screen.getByTestId('admin-identity-rebind-issuer'), 'https://env-idp.example.com');
    await user.click(next);
    await confirmDangerousAction(user, 'corporate');

    await waitFor(() => expect(rebinds).toHaveLength(1));
    expect(rebinds[0]?.body).toEqual({
      from_provider_key: '@environment',
      from_issuer: 'https://env-idp.example.com',
      reason_code: 'incident',
      reason: 'ticket 42',
    });
  });

  it('shows the super admin refusal in the words of the console', async () => {
    serve(() =>
      HttpResponse.json(
        { error: 'only a super admin can re-bind accounts to an identity provider', code: 'identity_binding_super_admin_required' },
        { status: 403 },
      ),
    );
    const user = userEvent.setup();
    renderAdminRoute(<AdminIdentityProvidersEditor />);
    await user.click(await screen.findByTestId('admin-identity-providers-rebind-corporate'));
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    await confirmDangerousAction(user, 'corporate');

    expect(await screen.findByTestId('admin-identity-providers-action-error')).toHaveTextContent(
      'Only a super admin can re-bind accounts to an identity provider.',
    );
    expect(screen.queryByTestId('admin-identity-providers-rebound')).not.toBeInTheDocument();
  });
});
