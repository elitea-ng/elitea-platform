/**
 * Console › the secret a step of an agent's plan waits for (ADR-0064, issue 3824),
 * through the real admin router at `/plans/$planId/slots/$step`.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider } from '@tanstack/react-router';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { getGetAgentPlanSlotResponseMock } from '@/shared/api/generated/admin/admin.msw';
import type { AgentPlanSlotPage } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { AGENT_PLAN_SLOT_EXAMPLE } from '../../../e2e/fixtures/agentPlanExample';

import { serveConsoleLevel } from './__tests__/viewOnly';
import { createAdminRouter } from './router';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const SECRET = 'SLOT-SECRET-SENTINEL';
const EMPTY: AgentPlanSlotPage = getGetAgentPlanSlotResponseMock();
const FILLED: AgentPlanSlotPage = {
  ...EMPTY,
  state: 'ready',
  open_slots: [],
  slot: { ...EMPTY.slot, filled: true, fingerprint: 'fp_0123456789abcdef', changed_at: '2026-12-22T10:05:00Z' },
};
const URL_PATTERN = `*/console/plans/${EMPTY.plan_id}/slots/0`;

it('serves the visual spec the contract example', () => {
  // The pinned visual container mounts only this app, so the spec carries a copy.
  expect(AGENT_PLAN_SLOT_EXAMPLE).toEqual(EMPTY);
});

let writes: { readonly method: string; readonly body: unknown }[] = [];
let client: QueryClient;

function serve(first: AgentPlanSlotPage, write: () => Response): void {
  const answer = async ({ request }: { request: Request }) => {
    const text = await request.text();
    writes.push({ method: request.method, body: text === '' ? null : JSON.parse(text) });
    return write();
  };
  server.use(http.get(URL_PATTERN, () => HttpResponse.json(first)), http.put(URL_PATTERN, answer), http.delete(URL_PATTERN, answer));
}

async function mount(): Promise<void> {
  window.history.replaceState(null, '', `/console/plans/${EMPTY.plan_id}/slots/0`);
  client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={createAdminRouter()} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  await screen.findByTestId('admin-nav', undefined, { timeout: 10_000 });
  await screen.findByTestId('agent-slot-summary', undefined, { timeout: 10_000 });
}

function contentOf(store: Storage): string {
  return Array.from({ length: store.length }, (_, i) => store.getItem(store.key(i) ?? '') ?? '').join('\n');
}

/** Everywhere the browser could keep the secret. */
function kept(): string {
  const storage = [window.sessionStorage, window.localStorage].map(contentOf).join();
  const mutations = client.getMutationCache().getAll().map((mutation) => JSON.stringify(mutation.state)).join();
  return `${storage}${mutations}${window.location.href}${document.body.innerHTML}`;
}

beforeEach(() => {
  writes = [];
  window.sessionStorage.clear();
  configureGeneratedClient({ baseUrl: '/api/v2' });
  serveConsoleLevel('write', 'break-glass');
});

afterEach(() => {
  resetGeneratedClient();
  server.events.removeAllListeners();
});

describe('the secret of a plan step', () => {
  it('sends the typed secret once, shows its fingerprint and keeps the value nowhere', async () => {
    const user = userEvent.setup();
    serve(EMPTY, () => HttpResponse.json(FILLED));
    await mount();
    expect(writes).toEqual([]);
    const field = screen.getByTestId('agent-slot-value');
    expect(field).toHaveAttribute('type', 'password');
    expect(screen.getByTestId('agent-slot-save')).toBeDisabled();
    await user.type(field, SECRET);
    await user.click(screen.getByTestId('agent-slot-save'));
    expect(await screen.findByTestId('agent-slot-fingerprint')).toHaveTextContent('fp_0123456789abcdef');
    expect(screen.getByTestId('agent-slot-complete')).toBeInTheDocument();
    expect(writes).toEqual([{ method: 'PUT', body: { secret: SECRET } }]);
    expect(field).toHaveValue('');
    await waitFor(() => expect(kept()).not.toContain(SECRET));
  });

  it('names a stored secret, and drops what was typed when the source changes', async () => {
    const user = userEvent.setup();
    serve(EMPTY, () =>
      HttpResponse.json({ error: 'This stored secret cannot be used here.', code: 'admin_mcp.slot_reference_refused' }, { status: 403 }),
    );
    await mount();
    await user.type(screen.getByTestId('agent-slot-value'), SECRET);
    await user.click(screen.getByRole('radio', { name: 'Use a secret that is stored already' }));
    expect(screen.getByTestId('agent-slot-value')).toHaveValue('');
    await user.type(screen.getByTestId('agent-slot-value'), 'team_key');
    await user.click(screen.getByTestId('agent-slot-save'));
    expect(await screen.findByTestId('agent-slot-error')).toHaveTextContent('This stored secret cannot be used here.');
    expect(writes).toEqual([{ method: 'PUT', body: { reference: 'team_key' } }]);
  });

  it('asks for a new sign-in for a critical step and keeps the secret in no storage', async () => {
    const user = userEvent.setup();
    serve(EMPTY, () =>
      HttpResponse.json(
        { error: { type: 'authentication_error', code: 'reauthentication_required', message: 'sign in again' } },
        { status: 401, headers: { 'X-Elitea-Reauthentication-Max-Age': '900', 'X-Elitea-Reauthentication-Method': 'form' } },
      ),
    );
    await mount();
    await user.type(screen.getByTestId('agent-slot-value'), SECRET);
    await user.click(screen.getByTestId('agent-slot-save'));
    expect(await screen.findByTestId('agent-slot-error')).toHaveTextContent('it was not kept');
    expect(screen.getByTestId('agent-slot-sign-in')).toHaveAttribute('href', expect.stringContaining('target_to='));
    expect(contentOf(window.sessionStorage)).not.toContain(SECRET);
  });

  it('deletes what was entered, and offers no reference for a setting that takes none', async () => {
    const user = userEvent.setup();
    serve({ ...FILLED, slot: { ...FILLED.slot, takes_reference: false } }, () => HttpResponse.json(EMPTY));
    await mount();
    expect(screen.queryByRole('radio')).not.toBeInTheDocument();
    await user.click(screen.getByTestId('agent-slot-clear'));
    await waitFor(() => expect(screen.queryByTestId('agent-slot-set')).not.toBeInTheDocument());
    expect(writes).toEqual([{ method: 'DELETE', body: null }]);
  });
});
