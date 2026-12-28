/**
 * Console › the approval of a critical plan on its page (ADR-0064, issue 3836),
 * through the real admin router at `/plans/$planId`.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider } from '@tanstack/react-router';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import { getGetAgentPlanResponseMock } from '@/shared/api/generated/admin/admin.msw';
import type { AgentPlan, AgentPlanApproval } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { server } from '@/test/setup';

import { returnedFlow, signInNavigation } from './AgentPlanApproval';
import { serveConsoleLevel } from './__tests__/viewOnly';
import { createAdminRouter } from './router';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const EXAMPLE: AgentPlan = getGetAgentPlanResponseMock();
const PLAN_URL = `*/console/plans/${EXAMPLE.id}`;
const FLOW = '0b5c3a52-6d0e-4d4e-9e27-0c1f0a4d9c11';

const NONE: AgentPlanApproval = {
  available: true,
  status: 'none',
  flow: '',
  expires_at: null,
  client_name: 'Coding agent',
  granted_at: '2026-12-20T09:00:00Z',
};
const CRITICAL: AgentPlan = { ...EXAMPLE, level: 'critical', decision: 'apply', approval: NONE };

let writes: { readonly path: string; readonly body: unknown }[] = [];

/** Serves the plan; a write is recorded and answers `after` (the page asked for the sign-in). */
function serve(plan: AgentPlan, after: Record<string, unknown> | AgentPlan = { url: `/auth/oidc/fresh?flow=${FLOW}`, flow: FLOW, expires_at: '2026-12-22T10:15:00Z' }): void {
  server.use(
    http.get(PLAN_URL, () => HttpResponse.json(plan)),
    http.post(`${PLAN_URL}/approval/:step?`, async ({ request, params }) => {
      const text = await request.text();
      writes.push({ path: ['approval', params['step']].filter(Boolean).join('/'), body: text === '' ? null : JSON.parse(text) });
      return HttpResponse.json(after);
    }),
  );
}

async function mount(search = ''): Promise<void> {
  window.history.replaceState(null, '', `/console/plans/${EXAMPLE.id}${search}`);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={createAdminRouter()} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
  await screen.findByTestId('admin-nav', undefined, { timeout: 10_000 });
  await screen.findByRole('heading', { level: 1, name: 'Plan of an agent' }, { timeout: 10_000 });
}

beforeEach(() => {
  writes = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  serveConsoleLevel('write', 'break-glass');
});

afterEach(() => {
  resetGeneratedClient();
  server.events.removeAllListeners();
  vi.restoreAllMocks();
});

describe('reading the return address', () => {
  it('takes the flow the sign-in added, and nothing else', () => {
    expect(returnedFlow(`?fresh_flow=${FLOW}`)).toBe(FLOW);
    expect(returnedFlow('?other=1')).toBe('');
    expect(returnedFlow('')).toBe('');
  });
});

describe('the approval of a critical plan', () => {
  it('names the client and when it was granted, and approves nothing when opened', async () => {
    serve(CRITICAL);
    await mount(`?fresh_flow=${FLOW}`);
    const section = await screen.findByTestId('agent-plan-approval');
    expect(screen.getByTestId('agent-plan-approval-client')).toHaveTextContent('Coding agent');
    expect(screen.getByTestId('agent-plan-approval-granted')).not.toBeEmptyDOMElement();
    expect(screen.getByTestId('agent-plan-approval-none')).toBeInTheDocument();
    expect(section).toHaveTextContent('Not approved');
    // Coming back with a flow the plan does not wait for changes nothing.
    expect(screen.queryByTestId('agent-plan-approval-complete')).not.toBeInTheDocument();
    expect(writes).toEqual([]);
  });

  it('shows the plan and the client as text, never as markup', async () => {
    const hostile = '<img src=x onerror="window.__approved=1">';
    serve({ ...CRITICAL, summary: hostile, approval: { ...NONE, client_name: hostile } });
    await mount();
    expect(await screen.findByTestId('agent-plan-approval-client')).toHaveTextContent(hostile);
    expect(document.querySelector('img[src="x"]')).toBeNull();
  });

  it('asks for the name and the reason, then sends the browser to the sign-in of Main', async () => {
    const user = userEvent.setup();
    const go = vi.spyOn(signInNavigation, 'go').mockImplementation(() => undefined);
    serve(CRITICAL);
    await mount();
    await user.click(await screen.findByTestId('agent-plan-approval-open'));
    await user.selectOptions(await screen.findByTestId('admin-dangerous-reason-code'), 'maintenance');
    await user.type(screen.getByTestId('admin-dangerous-reason-text'), 'retiring a provider');
    await user.type(screen.getByTestId('admin-dangerous-target'), 'Team Red');
    expect(screen.getByTestId('admin-dangerous-confirm')).toBeDisabled();
    await user.clear(screen.getByTestId('admin-dangerous-target'));
    await user.type(screen.getByTestId('admin-dangerous-target'), 'Team Blue');
    await user.click(screen.getByTestId('admin-dangerous-confirm'));
    await waitFor(() => expect(go).toHaveBeenCalledWith(`/auth/oidc/fresh?flow=${FLOW}`));
    expect(writes).toEqual([
      {
        path: 'approval',
        body: { digest: EXAMPLE.digest, typed_name: 'Team Blue', reason_code: 'maintenance', reason: 'retiring a provider' },
      },
    ]);
  });

  it('never goes to an address that is not on its own origin', async () => {
    const user = userEvent.setup();
    const go = vi.spyOn(signInNavigation, 'go').mockImplementation(() => undefined);
    serve(CRITICAL, { url: 'https://elsewhere.example/fresh', flow: FLOW, expires_at: '2026-12-22T10:15:00Z' });
    await mount();
    await user.click(await screen.findByTestId('agent-plan-approval-open'));
    await user.selectOptions(await screen.findByTestId('admin-dangerous-reason-code'), 'maintenance');
    await user.type(screen.getByTestId('admin-dangerous-reason-text'), 'x');
    await user.type(screen.getByTestId('admin-dangerous-target'), 'Team Blue');
    await user.click(screen.getByTestId('admin-dangerous-confirm'));
    expect(await screen.findByTestId('admin-dangerous-error')).toBeInTheDocument();
    expect(go).not.toHaveBeenCalled();
  });

  it('records the approval only when the person presses the button after the sign-in', async () => {
    const user = userEvent.setup();
    const requested: AgentPlan = { ...CRITICAL, approval: { ...NONE, status: 'requested', flow: FLOW } };
    const approved: AgentPlan = {
      ...CRITICAL,
      approval: { ...NONE, status: 'approved', expires_at: '2026-12-22T10:20:00Z' },
    };
    serve(requested, approved);
    await mount(`?fresh_flow=${FLOW}`);
    expect(await screen.findByTestId('agent-plan-approval-signed-in')).toBeInTheDocument();
    expect(writes).toEqual([]);
    await user.click(screen.getByTestId('agent-plan-approval-complete'));
    expect(await screen.findByTestId('agent-plan-approval-approved')).toHaveTextContent('Approved');
    expect(writes).toEqual([{ path: 'approval/complete', body: { flow: FLOW } }]);
    expect(screen.queryByTestId('agent-plan-approval-open')).not.toBeInTheDocument();
  });

  it('offers no approval where only the console applies the plan', async () => {
    serve({ ...CRITICAL, approval: { ...NONE, available: false } });
    await mount();
    await screen.findByTestId('agent-plan-summary');
    expect(screen.queryByTestId('agent-plan-approval')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Apply the plan' })).toBeInTheDocument();
  });
});
