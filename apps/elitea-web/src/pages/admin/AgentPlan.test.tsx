/**
 * Console › the page of a plan an agent made (ADR-0064, issue 3821), through the
 * real admin router at `/plans/$planId`, from the `v2.yaml` example.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider } from '@tanstack/react-router';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { getGetAgentPlanResponseMock } from '@/shared/api/generated/admin/admin.msw';
import type { AgentPlan } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { AGENT_PLAN_EXAMPLE } from '../../../e2e/fixtures/agentPlanExample';

import { serveConsoleLevel } from './__tests__/viewOnly';
import { createAdminRouter } from './router';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const EXAMPLE: AgentPlan = getGetAgentPlanResponseMock();
const PLAN_URL = `*/console/plans/${EXAMPLE.id}`;

it('serves the visual spec the contract example', () => {
  // The pinned visual container mounts only this app, so the spec carries a copy.
  expect(AGENT_PLAN_EXAMPLE).toEqual(EXAMPLE);
});

let writes: { readonly path: string; readonly body: unknown }[] = [];

/** Serves the plan; a write answers `after` (or the refusal) and is recorded. */
function serve(plan: AgentPlan, after: AgentPlan | { readonly status: number; readonly error: string } = plan): void {
  server.use(
    http.get(PLAN_URL, () => HttpResponse.json(plan)),
    http.post(`${PLAN_URL}/:decision`, async ({ request, params }) => {
      const text = await request.text();
      writes.push({ path: String(params['decision']), body: text === '' ? null : JSON.parse(text) });
      return 'status' in after && !('id' in after)
        ? HttpResponse.json({ error: after.error, code: 'admin_mcp.plan_changed' }, { status: after.status })
        : HttpResponse.json(after);
    }),
  );
}

async function mount(): Promise<void> {
  window.history.replaceState(null, '', `/console/plans/${EXAMPLE.id}`);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={createAdminRouter()} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  // The page mounts again under the console outlet once the capability document answers.
  await screen.findByTestId('admin-nav', undefined, { timeout: 10_000 });
  await screen.findByRole('heading', { level: 1, name: 'Plan of an agent' }, { timeout: 10_000 });
}

async function fillDialog(user: ReturnType<typeof userEvent.setup>, typed: string): Promise<void> {
  await user.selectOptions(await screen.findByTestId('admin-dangerous-reason-code'), 'request');
  await user.type(screen.getByTestId('admin-dangerous-reason-text'), 'weekly review');
  await user.type(screen.getByTestId('admin-dangerous-target'), typed);
}

beforeEach(() => {
  writes = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  serveConsoleLevel('write', 'break-glass');
});

afterEach(() => {
  resetGeneratedClient();
  server.events.removeAllListeners();
});

describe('the page of an agent plan', () => {
  it('names the console assistant as the maker of its own plan', async () => {
    serve({ ...EXAMPLE, client: 'console_assistant', via: 'assistant' });
    await mount();
    const summary = await screen.findByTestId('agent-plan-summary');
    expect(within(summary).getByText('Console assistant')).toBeInTheDocument();
    expect(within(summary).queryByText('console_assistant')).toBeNull();
  });

  it('shows the steps, the comparison and the reach, and writes nothing when opened', async () => {
    serve(EXAMPLE);
    await mount();
    expect(await screen.findByTestId('agent-plan-target')).toHaveTextContent('Team Blue');
    expect(screen.getByTestId('agent-plan-state')).toHaveTextContent('Open');
    expect(screen.getByTestId('agent-plan-people')).toHaveTextContent('unknown');
    expect(screen.getByTestId('agent-plan-projects')).toHaveTextContent('1');
    const step = screen.getByTestId('agent-plan-step-0');
    expect(step).toHaveTextContent('Dangerous');
    expect(step).toHaveTextContent('Not run');
    const changes = screen.getByTestId('agent-plan-changes');
    for (const text of ['limit_usd', '100', '250']) expect(changes).toHaveTextContent(text);
    expect(writes).toEqual([]);
  });

  it('confirms with the typed name, the reason and the content it showed', async () => {
    const user = userEvent.setup();
    serve(EXAMPLE, { ...EXAMPLE, decision: 'none', confirmation: { method: 'page', at: '2026-12-22T10:05:00Z' } });
    await mount();
    await user.click(await screen.findByRole('button', { name: 'Confirm the plan' }));
    await fillDialog(user, 'Team Red');
    expect(screen.getByTestId('admin-dangerous-confirm')).toBeDisabled();
    await user.clear(screen.getByTestId('admin-dangerous-target'));
    await user.type(screen.getByTestId('admin-dangerous-target'), 'Team Blue');
    await user.click(screen.getByTestId('admin-dangerous-confirm'));
    await waitFor(() => expect(screen.getByTestId('agent-plan-notice')).toHaveTextContent('You confirmed this plan'));
    expect(writes).toEqual([
      {
        path: 'confirm',
        body: { digest: EXAMPLE.digest, typed_name: 'Team Blue', reason_code: 'request', reason: 'weekly review' },
      },
    ]);
    expect(screen.queryByTestId('agent-plan-decide')).not.toBeInTheDocument();
  });

  it('applies a critical plan as a critical action, and shows what each step did', async () => {
    const user = userEvent.setup();
    const critical: AgentPlan = { ...EXAMPLE, level: 'critical', decision: 'apply' };
    serve(critical, {
      ...critical,
      state: 'partially_applied',
      decision: 'none',
      closed_at: '2026-12-22T10:06:00Z',
      steps: EXAMPLE.steps.map((step) => ({ ...step, status: 'failed' as const, error_code: 'x.failed' })),
    });
    await mount();
    await user.click(await screen.findByRole('button', { name: 'Apply the plan' }));
    expect(await screen.findByTestId('admin-dangerous-level')).toHaveTextContent('Critical action');
    await fillDialog(user, 'Team Blue');
    await user.click(screen.getByTestId('admin-dangerous-confirm'));
    expect(await screen.findByText('Partly applied')).toBeInTheDocument();
    expect(writes.map((write) => write.path)).toEqual(['apply']);
    expect(within(screen.getByTestId('agent-plan-step-0')).getByText('Error: x.failed')).toBeInTheDocument();
    expect(screen.queryByTestId('agent-plan-discard')).not.toBeInTheDocument();
  });

  it('shows why a confirmation was refused and keeps the dialog open', async () => {
    const user = userEvent.setup();
    serve(EXAMPLE, { status: 409, error: 'This plan is not as it was.' });
    await mount();
    await user.click(await screen.findByRole('button', { name: 'Confirm the plan' }));
    await fillDialog(user, 'Team Blue');
    await user.click(screen.getByTestId('admin-dangerous-confirm'));
    expect(await screen.findByTestId('admin-dangerous-error')).toHaveTextContent('This plan is not as it was.');
  });

  it('discards, and offers no decision on a plan that needs none', async () => {
    const user = userEvent.setup();
    serve({ ...EXAMPLE, level: 'none', decision: 'none' }, { ...EXAMPLE, decision: 'none', state: 'discarded' });
    await mount();
    await screen.findByTestId('agent-plan-summary');
    expect(screen.queryByTestId('agent-plan-decide')).not.toBeInTheDocument();
    await user.click(screen.getByTestId('agent-plan-discard'));
    await waitFor(() => expect(screen.getByTestId('agent-plan-state')).toHaveTextContent('Discarded'));
    expect(writes).toEqual([{ path: 'discard', body: null }]);
  });

  it('says that the plan of another person is not found', async () => {
    server.use(http.get(PLAN_URL, () => HttpResponse.json({ error: 'No plan of yours has this identifier.' }, { status: 404 })));
    await mount();
    expect(await screen.findByTestId('agent-plan-load-error')).toHaveTextContent('No plan of yours has this identifier.');
  });

  it('never shows a hidden value, only its fingerprint', async () => {
    serve({ ...EXAMPLE, diff: [{ step: 0, field: 'api_key', redacted: 'secret', fingerprint: 'fp_12' }, { step: 0, field: 'token', redacted: 'secret' }] });
    await mount();
    const changes = await screen.findByTestId('agent-plan-changes');
    expect(changes).toHaveTextContent('Hidden (fingerprint fp_12)');
  });

  it('lists the secrets a plan waits for and offers no decision before they are entered', async () => {
    const slot = { step: 0, label: 'API key', filled: false, reference: false, takes_reference: true, fingerprint: '', changed_at: null };
    serve({
      ...EXAMPLE,
      state: 'pending_slots',
      decision: 'fill',
      slots: [slot, { ...slot, step: 1, filled: true, fingerprint: 'fp_0123456789abcdef' }],
    });
    await mount();
    const empty = await screen.findByTestId('agent-plan-slot-0');
    expect(empty).toHaveTextContent('Not set');
    expect(within(empty).getByRole('link', { name: 'Enter the secret' })).toHaveAttribute(
      'href',
      expect.stringContaining(`/plans/${EXAMPLE.id}/slots/0`),
    );
    expect(screen.getByTestId('agent-plan-slot-1')).toHaveTextContent('fp_0123456789abcdef');
    expect(screen.queryByTestId('agent-plan-decide')).not.toBeInTheDocument();
    expect(screen.getByTestId('agent-plan-discard')).toBeInTheDocument();
  });
});
