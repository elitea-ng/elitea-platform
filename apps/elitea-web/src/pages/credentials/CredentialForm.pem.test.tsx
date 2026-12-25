/**
 * #3900: the GitHub App private key is a multi-line `.pem`. The form rendered
 * it as a single-line password input, which drops every line break of a
 * paste, so the stored key ran header, body and footer together and no
 * consumer could read it. Real QueryClient and MSW, as CredentialForm.test.tsx.
 */
import type { ReactElement } from 'react';

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { server } from '../../test/setup';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { renderCredentialsRoute } from './__tests__/testRouter';
import { CredentialForm } from './CredentialForm';
import type { CredentialFormContext } from './CredentialForm';

const BASE = '/api/v2';

class ResizeObserverStub {
  observe(): void {
    // no-op
  }
  disconnect(): void {
    // no-op
  }
}

beforeEach(() => {
  vi.stubGlobal('ResizeObserver', ResizeObserverStub);
  configureGeneratedClient({ baseUrl: BASE });
  server.use(http.get(`${BASE}/configurations/available/`, () => HttpResponse.json([GITHUB_TYPE])));
});

afterEach(() => {
  resetGeneratedClient();
  vi.unstubAllGlobals();
});

const CONTEXT: CredentialFormContext = { projectId: '00000007-0000-4000-8001-000000000000', isTeamProject: true, canUpdate: true, canDelete: true };

/** The GitHub credential's App fields, as the catalogue ships them. */
const GITHUB_TYPE = {
  type: 'github',
  section: 'credentials',
  config_schema: {
    title: 'GitHub',
    properties: {
      data: {
        properties: {
          app_id: { type: 'string', title: 'App ID', default: null },
          app_private_key: {
            type: 'string',
            title: 'App Private Key',
            description: 'Github APP private key',
            default: null,
            format: 'password',
            writeOnly: true,
          },
          access_token: { type: 'string', title: 'Access Token', default: null, format: 'password', writeOnly: true },
        },
      },
    },
  },
};

/** A made-up PEM shape: armour lines around a short body. Not a key. */
const PEM = ['-----BEGIN RSA PRIVATE KEY-----', 'QUJDREVGR0hJSktMTU5PUA==', 'UVJTVFVWV1hZWg==', '-----END RSA PRIVATE KEY-----'].join('\n');

function renderForm(ui: ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return renderCredentialsRoute(<QueryClientProvider client={client}>{ui}</QueryClientProvider>);
}

describe('CredentialForm — GitHub App private key (#3900)', () => {
  it('takes the key in a multi-line field and saves it with its line breaks', async () => {
    const user = userEvent.setup();
    let captured: { data?: Record<string, unknown> } | undefined;
    server.use(
      http.post(`${BASE}/configurations/configurations/00000007-0000-4000-8001-000000000000`, async ({ request }) => {
        captured = (await request.json()) as { data?: Record<string, unknown> };
        return HttpResponse.json({ uid: 'new-gh', type: 'github' });
      }),
    );
    const onSaved = vi.fn();
    renderForm(
      <CredentialForm
        context={CONTEXT}
        mode={{ kind: 'create', credentialType: 'github' }}
        onSaved={onSaved}
        onDiscarded={vi.fn()}
      />,
    );

    const keyField = await screen.findByLabelText('App Private Key', { exact: false });
    expect(keyField.tagName).toBe('TEXTAREA');
    // An ordinary secret keeps its single-line password input.
    expect(screen.getByLabelText('Access Token', { exact: false })).toHaveAttribute('type', 'password');

    await user.click(keyField);
    await user.paste(PEM);
    expect(keyField).toHaveValue(PEM);

    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'my-github-app' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(onSaved).toHaveBeenCalledTimes(1));
    expect(captured?.data?.['app_private_key']).toBe(PEM);
  });

  it('shows the multi-line field on edit too', async () => {
    server.use(
      http.get(`${BASE}/configurations/configuration/00000007-0000-4000-8001-000000000000/gh`, () =>
        HttpResponse.json({ uid: 'gh', type: 'github', elitea_title: 'existing-gh', data: { app_id: '42', app_private_key: PEM } }),
      ),
    );
    renderForm(
      <CredentialForm
        context={CONTEXT}
        mode={{ kind: 'edit', configId: 'gh' }}
        onSaved={vi.fn()}
        onDiscarded={vi.fn()}
      />,
    );
    await waitFor(() => expect(screen.getByLabelText('Name')).toHaveValue('existing-gh'));
    const keyField = screen.getByLabelText('App Private Key', { exact: false });
    expect(keyField.tagName).toBe('TEXTAREA');
    expect(keyField).toHaveValue(PEM);
    expect(keyField).toHaveAttribute('data-masked', 'true');
  });
});
