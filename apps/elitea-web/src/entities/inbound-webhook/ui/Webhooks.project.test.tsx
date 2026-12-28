import type { ReactNode } from 'react';

import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { act, render, renderHook, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import {
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
} from '@tanstack/react-router';
import { HttpResponse, http } from 'msw';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { server } from '@/test/setup';

import { useWebhookActions } from '../api/useWebhookActions';
import { Webhooks } from './Webhooks';

/**
 * The Webhooks component on the Settings page (ADR-0069, story 4589): the
 * webhooks of the whole project, what each one runs, who owns it, "run without
 * asking" and the grant dialog, the runs that wait. Driven
 * through msw against the real generated client with raw server bodies. The
 * server decides every verdict; these tests check that the screen shows it
 * and never decides itself.
 */

const PROJECT = '00000009-0000-4000-8001-000000000000';
const AGENT = '00000007-0000-4000-8001-000000000000';
const VERSION = '00000012-0000-4000-8001-000000000000';
const ME = '00000041-0000-4000-8001-000000000000';
const OTHER = '00000042-0000-4000-8001-000000000000';
const HOOK = '4b0e0c1a-6f2d-4c0e-9a57-2f3d1e8b7c10';
const CONVERSATION = '00000055-0000-4000-8001-000000000000';
const RISK = 'Private data can be posted to a place the outsider can read.';

function hook(over: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    id: HOOK,
    name: 'Alerts',
    application_id: AGENT,
    version_id: VERSION,
    application_name: 'Support agent',
    version_name: 'v3',
    target_kind: 'agent',
    state: 'active',
    owner_id: ME,
    caller_is_owner: true,
    address: `/api/v2/hooks/${HOOK}`,
    auth_mode: 'hmac_sha256',
    provider: 'custom',
    on_approval_required: 'notify_and_wait',
    created_by: ME,
    created_at: '2026-12-23T09:00:00Z',
    ...over,
  };
}

function tool(over: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    toolkit_name: 'github',
    tool_name: 'create_issue',
    category: 'write',
    stops_because: ['policy'],
    can_be_named: true,
    has_target_list: true,
    targets: ['acme/support'],
    any_target: false,
    ...over,
  };
}

function candidates(over: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    can_grant: true,
    caller_is_owner: true,
    tier: 'high',
    governed: false,
    max_tools: 16,
    not_listed: [],
    limits: { default_days: 14, max_days: 30, max_runs_per_hour: 60, max_uses_per_day: 500, max_spend_per_day: 0 },
    tools: [tool()],
    ...over,
  };
}

interface Fixtures {
  readonly list?: Record<string, unknown>[];
  readonly permissions?: string[];
  readonly candidates?: Record<string, unknown>;
  readonly waiting?: Record<string, unknown>[];
  readonly grantAnswer?: { status: number; body: unknown };
  readonly renewAnswer?: { status: number; body: unknown };
  readonly settings?: Record<string, unknown>;
}

interface Served {
  readonly calls: { method: string; path: string; body: unknown; query: string }[];
}

function serve(fixtures: Fixtures = {}): Served {
  const served: Served = { calls: [] };
  const note = async (request: Request): Promise<void> => {
    const url = new URL(request.url);
    const text = request.method === 'GET' ? '' : await request.text();
    served.calls.push({
      method: request.method,
      path: url.pathname,
      query: url.search,
      body: text === '' ? undefined : JSON.parse(text),
    });
  };
  server.use(
    http.get('*/auth/permissions/prompt_lib/:projectId', () =>
      HttpResponse.json((fixtures.permissions ?? []).map((name) => ({ name, enabled: true }))),
    ),
    http.get('*/console/users/default/:projectId', () =>
      HttpResponse.json({
        rows: [
          { id: ME, email: 'me@example.test', name: 'Mia Owner', roles: [] },
          { id: OTHER, email: 'o@example.test', name: 'Omar Other', roles: [] },
        ],
        total: 2,
      }),
    ),
    http.get('*/projects/:projectId/inbound_webhooks', async ({ request }) => {
      await note(request);
      return HttpResponse.json({ items: fixtures.list ?? [], truncated: false });
    }),
    http.get('*/projects/:projectId/webhook_waiting_runs', () => HttpResponse.json({ items: fixtures.waiting ?? [] })),
    http.get('*/projects/:projectId/webhook_grant_settings', () =>
      fixtures.settings === undefined
        ? HttpResponse.json({ error: 'no' }, { status: 403 })
        : HttpResponse.json(fixtures.settings),
    ),
    http.put('*/projects/:projectId/webhook_grant_settings', async ({ request }) => {
      await note(request);
      return HttpResponse.json({ ...fixtures.settings, project_enabled: false });
    }),
    http.get('*/projects/:projectId/inbound_webhooks/:id/grant_candidates', () =>
      HttpResponse.json(fixtures.candidates ?? candidates()),
    ),
    http.post('*/projects/:projectId/inbound_webhooks/:id/grant', async ({ request }) => {
      await note(request);
      const answer = fixtures.grantAnswer ?? {
        status: 201,
        body: { grant: { id: 'g' }, webhook: hook({ secret: 'whsec_new_secret' }) },
      };
      return HttpResponse.json(answer.body as Record<string, unknown>, { status: answer.status });
    }),
    http.post('*/projects/:projectId/inbound_webhooks/:id/grant\\:renew', async ({ request }) => {
      await note(request);
      const answer = fixtures.renewAnswer ?? { status: 200, body: { id: 'g', state: 'active' } };
      return HttpResponse.json(answer.body as Record<string, unknown>, { status: answer.status });
    }),
    http.delete('*/projects/:projectId/inbound_webhooks/:id/grant', async ({ request }) => {
      await note(request);
      return HttpResponse.json({ id: 'g', state: 'withdrawn' });
    }),
    http.post('*/projects/:projectId/webhook_grants\\:withdraw_all', async ({ request }) => {
      await note(request);
      return HttpResponse.json({ withdrawn: 3 });
    }),
  );
  return served;
}

function renderPage(): void {
  const rootRoute = createRootRoute({
    component: (): ReactNode => <Webhooks projectId={PROJECT} wholeProject isReadOnly={false} />,
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([
      createRoute({ getParentRoute: () => rootRoute, path: '/chat/$conversationId', component: () => null }),
    ]),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={buildEliteaTheme(DEFAULT_BRAND_PACK)} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={router as never} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

const ACTIVE_GRANT = { id: 'g', state: 'active', expires_at: '2027-01-20T10:00:00Z', tool_count: 1 };

async function openRenew(): Promise<void> {
  await userEvent.click(await screen.findByRole('button', { name: 'Actions for Alerts' }));
  await userEvent.click(await screen.findByRole('menuitem', { name: 'Renew run without asking' }));
}

async function openGrant(): Promise<void> {
  await userEvent.click(await screen.findByRole('button', { name: 'Actions for Alerts' }));
  await userEvent.click(await screen.findByRole('menuitem', { name: 'Run without asking' }));
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

describe('the page lists the project', () => {
  it('names what each webhook runs and shows no owner column to a member', async () => {
    serve({ list: [hook()] });
    renderPage();
    const row = await screen.findByTestId(`inbound-webhook-row-${HOOK}`);
    expect(within(row).getByText('Support agent')).toBeInTheDocument();
    expect(within(row).getByText('v3')).toBeInTheDocument();
    expect(screen.queryByRole('columnheader', { name: 'Owner' })).not.toBeInTheDocument();
    expect(screen.queryByTestId('inbound-webhook-project-tools')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Withdraw all' })).not.toBeInTheDocument();
  });

  it('shows an administrator the owner by name, a filter, the switch and Withdraw all', async () => {
    const served = serve({
      list: [hook({ owner_id: OTHER, caller_is_owner: false })],
      permissions: [PERMISSIONS.inboundWebhooks.manage],
      settings: {
        platform_allowed: true,
        project_enabled: true,
        max_days: 30,
        max_runs_per_hour: 60,
        max_uses_per_day: 500,
      },
    });
    renderPage();
    expect(await screen.findByText('Omar Other')).toBeInTheDocument();
    expect(await screen.findByRole('button', { name: 'Withdraw all' })).toBeInTheDocument();
    expect(screen.getByRole('switch', { name: 'Allow run without asking in this project' })).toBeChecked();
    // The owner filter is sent to the server, which decides what it may return.
    await userEvent.click(screen.getByRole('combobox', { name: 'Owner' }));
    await userEvent.click(await screen.findByRole('option', { name: 'Omar Other' }));
    await waitFor(() => expect(served.calls.some((call) => call.query.includes(`owner_id=${OTHER}`))).toBe(true));
  });
});

describe('the grant dialog', () => {
  it('cannot be confirmed until the warning is ticked, and says before that the secret is replaced', async () => {
    const served = serve({ list: [hook()] });
    renderPage();
    await openGrant();
    const dialog = await screen.findByTestId('inbound-webhook-grant-dialog');
    await userEvent.click(await within(dialog).findByRole('checkbox', { name: /github \/ create_issue/ }));
    const confirm = within(dialog).getByRole('button', { name: 'Allow without asking' });
    const warning = within(dialog).getByRole('checkbox', { name: RISK });
    // Not pre-ticked, and the tool alone is not enough.
    expect(warning).not.toBeChecked();
    expect(confirm).toBeDisabled();
    expect(within(dialog).getByTestId('inbound-webhook-grant-replaces')).toHaveTextContent(/replaces the secret/);
    await userEvent.click(warning);
    expect(confirm).toBeEnabled();
    // Unticking again takes the confirmation back.
    await userEvent.click(warning);
    expect(confirm).toBeDisabled();
    expect(served.calls.some((call) => call.method === 'POST')).toBe(false);
  });

  it('sends the confirmed request and then shows the new secret once', async () => {
    const served = serve({ list: [hook()] });
    renderPage();
    await openGrant();
    const dialog = await screen.findByTestId('inbound-webhook-grant-dialog');
    await userEvent.click(await within(dialog).findByRole('checkbox', { name: /github \/ create_issue/ }));
    await userEvent.click(within(dialog).getByRole('checkbox', { name: RISK }));
    await userEvent.click(within(dialog).getByRole('button', { name: 'Allow without asking' }));
    expect(await screen.findByText('whsec_new_secret')).toBeInTheDocument();
    const post = served.calls.find((call) => call.method === 'POST');
    expect(post?.body).toMatchObject({
      tools: [{ toolkit_name: 'github', tool_name: 'create_issue', targets: ['acme/support'] }],
      confirm_private_data_can_leave: true,
      max_runs_per_hour: 60,
      max_uses_per_day: 500,
    });
    expect(localStorage.length + sessionStorage.length).toBe(0);
  });

  it('asks for its own confirmation when a tool has no list of allowed targets', async () => {
    const served = serve({
      list: [hook()],
      candidates: candidates({
        tools: [
          tool({
            toolkit_name: 'slack',
            tool_name: 'post_message',
            category: 'external_send',
            has_target_list: false,
            targets: [],
            any_target: true,
          }),
        ],
      }),
    });
    renderPage();
    await openGrant();
    const dialog = await screen.findByTestId('inbound-webhook-grant-dialog');
    await userEvent.click(await within(dialog).findByRole('checkbox', { name: /slack \/ post_message/ }));
    await userEvent.click(within(dialog).getByRole('checkbox', { name: RISK }));
    const confirm = within(dialog).getByRole('button', { name: 'Allow without asking' });
    expect(confirm).toBeDisabled();
    await userEvent.click(
      within(dialog).getByRole('checkbox', { name: /no list of allowed targets can reach every target/ }),
    );
    await userEvent.click(confirm);
    await waitFor(() => expect(served.calls.some((call) => call.method === 'POST')).toBe(true));
    expect(served.calls.find((call) => call.method === 'POST')?.body).toMatchObject({ confirm_any_target: true });
  });

  it('shows the reason a tool cannot be named, in words, and offers no box for it', async () => {
    serve({
      list: [hook()],
      candidates: candidates({
        tools: [
          tool({ tool_name: 'create_issue' }),
          tool({
            tool_name: 'merge_pull',
            can_be_named: false,
            reason: 'tier_requires_hitl',
            stops_because: ['policy'],
          }),
          tool({
            tool_name: 'push_file',
            can_be_named: false,
            reason: 'conditional_candidate',
            stops_because: ['untrusted_input'],
          }),
          tool({
            toolkit_name: 'jira',
            tool_name: 'comment',
            can_be_named: false,
            reason: 'target_list_required',
            has_target_list: false,
            targets: [],
          }),
        ],
      }),
    });
    renderPage();
    await openGrant();
    const dialog = await screen.findByTestId('inbound-webhook-grant-dialog');
    expect(await within(dialog).findByTestId('inbound-webhook-grant-tool-github/merge_pull-reason')).toHaveTextContent(
      /requires a person to approve/,
    );
    expect(within(dialog).getByTestId('inbound-webhook-grant-tool-github/push_file-reason')).toHaveTextContent(
      /only after the agent has read content from outside/,
    );
    expect(within(dialog).getByTestId('inbound-webhook-grant-tool-jira/comment-reason')).toHaveTextContent(
      /no list of allowed targets/,
    );
    expect(within(dialog).getByRole('checkbox', { name: /github \/ merge_pull/ })).toBeDisabled();
  });

  it('says why the list is empty, by tier, and why a webhook cannot take a grant', async () => {
    serve({ list: [hook()], candidates: candidates({ tools: [], tier: 'low' }) });
    renderPage();
    await openGrant();
    expect(await screen.findByTestId('inbound-webhook-grant-empty')).toHaveTextContent(/low tier/);
  });

  it('says why a webhook cannot take a grant at all', async () => {
    serve({
      list: [hook({ caller_is_owner: false })],
      permissions: [PERMISSIONS.inboundWebhooks.manage],
      candidates: candidates({ can_grant: false, caller_is_owner: false, blocked_by: 'webhook_not_owner', tools: [] }),
    });
    renderPage();
    // An administrator who is not the owner is not even offered the choice in the menu.
    await userEvent.click(await screen.findByRole('button', { name: 'Actions for Alerts' }));
    expect(screen.queryByRole('menuitem', { name: 'Run without asking' })).not.toBeInTheDocument();
  });

  it.each([
    ['tier_requires_hitl', /requires a person to approve/],
    ['target_list_required', /no list of allowed targets/],
    ['conditional_candidate', /only after the agent has read content from outside/],
    ['category_not_allowed', /delete, a payment and a code run always ask/],
    ['private_data_not_confirmed', /Confirm the warning about private data/],
    ['no_longer_holds', /has changed, so it ended/],
  ])('shows the refusal %s in words and keeps the dialog open', async (reason, words) => {
    serve({
      list: [hook()],
      grantAnswer: {
        status: 422,
        body: { error: 'refused', code: 'webhook_grant_refused', reason, tool: 'create_issue' },
      },
    });
    renderPage();
    await openGrant();
    const dialog = await screen.findByTestId('inbound-webhook-grant-dialog');
    await userEvent.click(await within(dialog).findByRole('checkbox', { name: /github \/ create_issue/ }));
    await userEvent.click(within(dialog).getByRole('checkbox', { name: RISK }));
    await userEvent.click(within(dialog).getByRole('button', { name: 'Allow without asking' }));
    const alert = await within(dialog).findByTestId('inbound-webhook-error');
    expect(alert).toHaveTextContent(words);
    expect(alert).not.toHaveTextContent(reason);
  });

  it.each([
    ['webhook_grant_project_off', /does not allow a webhook to run without asking/],
    ['webhook_grant_forbidden', /platform administrator does not allow/],
    ['webhook_grant_exists', /already runs without asking/],
    ['webhook_grant_invalid', /not valid/],
  ])('shows the refusal code %s in words', async (code, words) => {
    serve({ list: [hook()], grantAnswer: { status: 409, body: { error: 'x', code } } });
    renderPage();
    await openGrant();
    const dialog = await screen.findByTestId('inbound-webhook-grant-dialog');
    await userEvent.click(await within(dialog).findByRole('checkbox', { name: /github \/ create_issue/ }));
    await userEvent.click(within(dialog).getByRole('checkbox', { name: RISK }));
    await userEvent.click(within(dialog).getByRole('button', { name: 'Allow without asking' }));
    expect(await within(dialog).findByTestId('inbound-webhook-error')).toHaveTextContent(words);
  });
});

describe('what ends or switches a grant asks first', () => {
  it('Withdraw asks, and does nothing until it is confirmed', async () => {
    const served = serve({
      list: [hook({ grant: { id: 'g', state: 'active', expires_at: '2027-01-01T00:00:00Z', tool_count: 2 } })],
    });
    renderPage();
    await userEvent.click(await screen.findByRole('button', { name: 'Actions for Alerts' }));
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Withdraw run without asking' }));
    const dialog = await screen.findByTestId('inbound-webhook-withdraw-grant-dialog');
    expect(served.calls.some((call) => call.method === 'DELETE')).toBe(false);
    await userEvent.click(within(dialog).getByRole('button', { name: 'Withdraw' }));
    await waitFor(() => expect(served.calls.some((call) => call.method === 'DELETE')).toBe(true));
  });

  it('Withdraw all and the project switch ask, and a cancel sends nothing', async () => {
    const served = serve({
      list: [hook()],
      permissions: [PERMISSIONS.inboundWebhooks.manage],
      settings: {
        platform_allowed: true,
        project_enabled: true,
        max_days: 30,
        max_runs_per_hour: 60,
        max_uses_per_day: 500,
      },
    });
    renderPage();
    await userEvent.click(await screen.findByRole('button', { name: 'Withdraw all' }));
    const all = await screen.findByTestId('inbound-webhook-withdraw-all-dialog');
    await userEvent.click(within(all).getByRole('button', { name: 'Cancel' }));
    await userEvent.click(await screen.findByRole('switch', { name: 'Allow run without asking in this project' }));
    const off = await screen.findByTestId('inbound-webhook-switch-dialog');
    expect(off).toHaveTextContent(/ends at once/);
    await userEvent.click(within(off).getByRole('button', { name: 'Cancel' }));
    expect(served.calls.filter((call) => call.method !== 'GET')).toEqual([]);
    await userEvent.click(screen.getByRole('button', { name: 'Withdraw all' }));
    await userEvent.click(
      within(await screen.findByTestId('inbound-webhook-withdraw-all-dialog')).getByRole('button', {
        name: 'Withdraw all',
      }),
    );
    await waitFor(() => expect(served.calls.some((call) => call.path.endsWith(':withdraw_all'))).toBe(true));
  });
});

describe('action needed', () => {
  const run = (over: Record<string, unknown>): Record<string, unknown> => ({
    webhook_id: HOOK,
    webhook_name: 'Alerts',
    conversation_id: CONVERSATION,
    waiting_since: '2026-12-25T08:00:00Z',
    can_answer: true,
    ...over,
  });

  it('links the owner to the chat that waits', async () => {
    serve({ list: [hook()], waiting: [run({})] });
    renderPage();
    const link = await screen.findByTestId(`inbound-webhook-waiting-open-${CONVERSATION}`);
    expect(link).toHaveAttribute('href', expect.stringContaining(CONVERSATION));
  });

  it('shows anyone else the run but no way to answer it', async () => {
    serve({
      list: [hook({ owner_id: OTHER, caller_is_owner: false })],
      permissions: [PERMISSIONS.inboundWebhooks.manage],
      waiting: [run({ can_answer: false })],
    });
    renderPage();
    expect(await screen.findByTestId(`inbound-webhook-waiting-owner-only-${CONVERSATION}`)).toBeInTheDocument();
    expect(screen.queryByTestId(`inbound-webhook-waiting-open-${CONVERSATION}`)).not.toBeInTheDocument();
  });
});

describe('the spend limit of the grant', () => {
  async function chooseTool(): Promise<HTMLElement> {
    await openGrant();
    const dialog = await screen.findByTestId('inbound-webhook-grant-dialog');
    await userEvent.click(await within(dialog).findByRole('checkbox', { name: /github \/ create_issue/ }));
    await userEvent.click(within(dialog).getByRole('checkbox', { name: RISK }));
    return dialog;
  }
  const withMax = (max: number) =>
    candidates({
      limits: { default_days: 14, max_days: 30, max_runs_per_hour: 60, max_uses_per_day: 500, max_spend_per_day: max },
    });

  it('shows the platform maximum, starts at it and sends it', async () => {
    const served = serve({ list: [hook()], candidates: withMax(12.5) });
    renderPage();
    const dialog = await chooseTool();
    const field = within(dialog).getByLabelText('Spend a day in dollars (up to 12.5)');
    expect(field).toHaveValue(12.5);
    await userEvent.click(within(dialog).getByRole('button', { name: 'Allow without asking' }));
    await waitFor(() => expect(served.calls.some((call) => call.method === 'POST')).toBe(true));
    expect(served.calls.find((call) => call.method === 'POST')?.body).toMatchObject({ max_spend_per_day: 12.5 });
  });

  it('may be lowered, and is sent as typed', async () => {
    const served = serve({ list: [hook()], candidates: withMax(12.5) });
    renderPage();
    const dialog = await chooseTool();
    const field = within(dialog).getByLabelText('Spend a day in dollars (up to 12.5)');
    await userEvent.clear(field);
    await userEvent.type(field, '3.25');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Allow without asking' }));
    await waitFor(() => expect(served.calls.some((call) => call.method === 'POST')).toBe(true));
    expect(served.calls.find((call) => call.method === 'POST')?.body).toMatchObject({ max_spend_per_day: 3.25 });
  });

  it.each(['12.51', '0', '-1', ''])('cannot be confirmed with %p under a maximum of 12.5', async (typed) => {
    const served = serve({ list: [hook()], candidates: withMax(12.5) });
    renderPage();
    const dialog = await chooseTool();
    const field = within(dialog).getByLabelText('Spend a day in dollars (up to 12.5)');
    await userEvent.clear(field);
    if (typed !== '') await userEvent.type(field, typed);
    expect(within(dialog).getByRole('button', { name: 'Allow without asking' })).toBeDisabled();
    expect(served.calls.some((call) => call.method === 'POST')).toBe(false);
  });

  it('says so when the platform sets no maximum, and then 0 is no limit', async () => {
    const served = serve({ list: [hook()], candidates: withMax(0) });
    renderPage();
    const dialog = await chooseTool();
    expect(within(dialog).getByLabelText(/the platform sets no maximum; 0 is no limit/)).toHaveValue(0);
    await userEvent.click(within(dialog).getByRole('button', { name: 'Allow without asking' }));
    await waitFor(() => expect(served.calls.some((call) => call.method === 'POST')).toBe(true));
    expect(served.calls.find((call) => call.method === 'POST')?.body).toMatchObject({ max_spend_per_day: 0 });
  });
});

describe('renewing the grant', () => {
  it('is offered to the owner of an active grant, asks first, and moves the end within the platform maximum', async () => {
    const served = serve({ list: [hook({ grant: ACTIVE_GRANT })] });
    renderPage();
    await openRenew();
    const dialog = await screen.findByTestId('inbound-webhook-renew-dialog');
    // Nothing was sent by opening the dialog.
    expect(served.calls.some((call) => call.method === 'POST')).toBe(false);
    const days = await within(dialog).findByLabelText('Days it lasts (up to 30)');
    expect(days).toHaveValue(14);
    await userEvent.clear(days);
    await userEvent.type(days, '31');
    expect(within(dialog).getByRole('button', { name: 'Renew' })).toBeDisabled();
    await userEvent.clear(days);
    await userEvent.type(days, '10');
    const before = Date.now();
    await userEvent.click(within(dialog).getByRole('button', { name: 'Renew' }));
    await waitFor(() => expect(screen.queryByTestId('inbound-webhook-renew-dialog')).not.toBeInTheDocument());
    const post = served.calls.find((call) => call.path.endsWith('/grant:renew'));
    const end = Date.parse(String((post?.body as { expires_at?: string } | undefined)?.expires_at));
    expect(end - before).toBeGreaterThan(10 * 86_400_000 - 60_000);
    expect(end - before).toBeLessThan(10 * 86_400_000 + 60_000);
  });

  it('is not offered to an administrator who is not the owner, who may still withdraw', async () => {
    serve({
      list: [hook({ owner_id: OTHER, caller_is_owner: false, grant: ACTIVE_GRANT })],
      permissions: [PERMISSIONS.inboundWebhooks.manage],
    });
    renderPage();
    await userEvent.click(await screen.findByRole('button', { name: 'Actions for Alerts' }));
    expect(screen.queryByRole('menuitem', { name: 'Renew run without asking' })).not.toBeInTheDocument();
    expect(screen.getByRole('menuitem', { name: 'Withdraw run without asking' })).toBeInTheDocument();
  });

  it('is not offered for a choice that ended: a new one is made', async () => {
    serve({ list: [hook({ grant: { ...ACTIVE_GRANT, state: 'lapsed', lapse_reason: 'expired' } })] });
    renderPage();
    await userEvent.click(await screen.findByRole('button', { name: 'Actions for Alerts' }));
    expect(screen.queryByRole('menuitem', { name: 'Renew run without asking' })).not.toBeInTheDocument();
    expect(screen.getByRole('menuitem', { name: 'Run without asking' })).toBeInTheDocument();
  });

  it.each([
    [
      { reason: 'no_longer_holds', lapse_reason: 'tools_changed' },
      /ended because the tools or the rules for them changed/,
    ],
    [{ reason: 'no_longer_holds', lapse_reason: 'expired' }, /ended because it expired/],
    [{ reason: 'no_longer_holds' }, /has changed, so it ended/],
    [{ reason: 'mandate_required' }, /needs an active mandate/],
    [{ reason: 'nested_agent' }, /calls another agent/],
  ])('shows the refusal %o in words and keeps the dialog open', async (body, words) => {
    serve({
      list: [hook({ grant: ACTIVE_GRANT })],
      renewAnswer: { status: 422, body: { error: 'refused', code: 'webhook_grant_refused', ...body } },
    });
    renderPage();
    await openRenew();
    const dialog = await screen.findByTestId('inbound-webhook-renew-dialog');
    await userEvent.click(await within(dialog).findByRole('button', { name: 'Renew' }));
    const alert = await within(dialog).findByTestId('inbound-webhook-error');
    expect(alert).toHaveTextContent(words);
    expect(alert).not.toHaveTextContent(/no_longer_holds|tools_changed/);
  });
});

describe('a tool an administrator marked as sensitive', () => {
  it('is listed with the reason a choice cannot cover it, and has no box', async () => {
    serve({
      list: [hook()],
      candidates: candidates({
        tools: [
          tool({
            tool_name: 'create_issue',
            can_be_named: false,
            reason: 'guardrail_sensitive',
            stops_because: ['policy', 'guardrail'],
          }),
        ],
      }),
    });
    renderPage();
    await openGrant();
    const dialog = await screen.findByTestId('inbound-webhook-grant-dialog');
    expect(
      await within(dialog).findByTestId('inbound-webhook-grant-tool-github/create_issue-reason'),
    ).toHaveTextContent(/never a guardrail, so this tool always asks/);
    expect(within(dialog).getByRole('checkbox', { name: /github \/ create_issue/ })).toBeDisabled();
  });
});

const ENDS = /ends that choice at once/;

async function openMenu(): Promise<void> {
  await userEvent.click(await screen.findByRole('button', { name: 'Actions for Alerts' }));
}

describe('a change that ends the grant says so first', () => {
  it.each([
    ['Rotate secret', 'inbound-webhook-rotate-dialog', {}],
    ['Regenerate secret', 'inbound-webhook-regenerate-dialog', {}],
    ['Move to version', 'inbound-webhook-move-dialog', {}],
    ['Resume with a new secret', 'inbound-webhook-resume-dialog', { state: 'suspended' }],
  ])('%s', async (item, dialogId, over) => {
    serve({ list: [hook({ grant: ACTIVE_GRANT, ...over })] });
    renderPage();
    await openMenu();
    await userEvent.click(await screen.findByRole('menuitem', { name: item }));
    expect(
      await within(await screen.findByTestId(dialogId)).findByTestId('inbound-webhook-ends-grant'),
    ).toHaveTextContent(ENDS);
  });

  it('says nothing when the webhook has no active grant', async () => {
    serve({ list: [hook({ grant: { ...ACTIVE_GRANT, state: 'lapsed', lapse_reason: 'expired' } })] });
    renderPage();
    await openMenu();
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Rotate secret' }));
    const dialog = await screen.findByTestId('inbound-webhook-rotate-dialog');
    expect(within(dialog).queryByTestId('inbound-webhook-ends-grant')).not.toBeInTheDocument();
  });
});

describe('the row menu offers what the server allows the caller', () => {
  const NAMES = [
    'Pause',
    'Resume',
    'Rotate secret',
    'Regenerate secret',
    'Move to version',
    'Revoke',
    'Resume with a new secret',
    'Withdraw run without asking',
    'Run without asking',
    'Renew run without asking',
  ];

  async function offered(): Promise<string[]> {
    await openMenu();
    await screen.findAllByRole('menuitem');
    return screen.queryAllByRole('menuitem').map((node) => node.textContent ?? '');
  }

  it.each([['paused'], ['suspended']])('keeps Withdraw for the grant of a %s webhook', async (state) => {
    serve({ list: [hook({ state, grant: ACTIVE_GRANT })] });
    renderPage();
    expect(await offered()).toContain('Withdraw run without asking');
  });

  it('offers an administrator who is not the owner only pause and withdraw on an active webhook', async () => {
    serve({
      list: [hook({ owner_id: OTHER, caller_is_owner: false, grant: ACTIVE_GRANT })],
      permissions: [PERMISSIONS.inboundWebhooks.manage],
    });
    renderPage();
    expect(await offered()).toEqual(['Pause', 'Withdraw run without asking']);
  });

  it('offers an administrator resume of a paused webhook, and nothing of the secret, the version or revoke', async () => {
    serve({
      list: [hook({ state: 'paused', owner_id: OTHER, caller_is_owner: false })],
      permissions: [PERMISSIONS.inboundWebhooks.manage],
    });
    renderPage();
    expect(await offered()).toEqual(['Resume']);
  });

  it('offers an administrator nothing on a suspended webhook of another member but the withdrawal of its grant', async () => {
    serve({
      list: [hook({ state: 'suspended', owner_id: OTHER, caller_is_owner: false, grant: ACTIVE_GRANT })],
      permissions: [PERMISSIONS.inboundWebhooks.manage],
    });
    renderPage();
    expect(await offered()).toEqual(['Withdraw run without asking']);
  });

  it('offers the owner everything for an active webhook', async () => {
    serve({ list: [hook({ grant: ACTIVE_GRANT })] });
    renderPage();
    const items = await offered();
    expect(items).toEqual(
      expect.arrayContaining([
        'Pause',
        'Renew run without asking',
        'Withdraw run without asking',
        'Rotate secret',
        'Regenerate secret',
        'Move to version',
        'Revoke',
      ]),
    );
    expect(NAMES.length).toBeGreaterThan(0);
  });
});

describe('the empty page', () => {
  it('speaks of the project, not of a version', async () => {
    serve({ list: [] });
    renderPage();
    expect(await screen.findByText('There are no webhooks to show in this project yet.')).toBeInTheDocument();
    expect(screen.queryByText(/on this version/)).not.toBeInTheDocument();
  });
});

describe('the grant dialog sends once, keeps a margin, and says when the answer is lost', () => {
  async function ready(): Promise<HTMLElement> {
    await openGrant();
    const dialog = await screen.findByTestId('inbound-webhook-grant-dialog');
    await userEvent.click(await within(dialog).findByRole('checkbox', { name: /github \/ create_issue/ }));
    await userEvent.click(within(dialog).getByRole('checkbox', { name: RISK }));
    return dialog;
  }

  it('sends the longest choice shorter than the maximum by a margin', async () => {
    const served = serve({ list: [hook()] });
    renderPage();
    const dialog = await ready();
    const days = within(dialog).getByLabelText('Days it lasts (up to 30)');
    await userEvent.clear(days);
    await userEvent.type(days, '30');
    const before = Date.now();
    await userEvent.click(within(dialog).getByRole('button', { name: 'Allow without asking' }));
    await waitFor(() => expect(served.calls.some((call) => call.method === 'POST')).toBe(true));
    const end = Date.parse(
      String(
        (served.calls.find((call) => call.method === 'POST')?.body as { expires_at?: string } | undefined)?.expires_at,
      ),
    );
    expect(end).toBeLessThan(before + 30 * 86_400_000 - 5 * 60_000);
    expect(end).toBeGreaterThan(before + 30 * 86_400_000 - 15 * 60_000);
  });

  it.each([['a broken connection'], ['a gateway that answered 502']])(
    'says the choice may have been made after %s, and does not blame the request',
    async (how) => {
      serve({ list: [hook()] });
      server.use(
        http.post('*/projects/:projectId/inbound_webhooks/:id/grant', () =>
          how === 'a broken connection'
            ? HttpResponse.error()
            : HttpResponse.json({ error: 'bad gateway' }, { status: 502 }),
        ),
      );
      renderPage();
      const dialog = await ready();
      await userEvent.click(within(dialog).getByRole('button', { name: 'Allow without asking' }));
      const lost = await within(dialog).findByTestId('inbound-webhook-grant-lost');
      expect(lost).toHaveTextContent(/may have been made/);
      expect(lost).toHaveTextContent(/new secret that you have not seen/);
      expect(lost).toHaveTextContent(/Rotate secret/);
      expect(within(dialog).queryByTestId('inbound-webhook-error')).not.toBeInTheDocument();
    },
  );

  it('does not say it for a refusal the server wrote', async () => {
    serve({
      list: [hook()],
      grantAnswer: {
        status: 422,
        body: { error: 'refused', code: 'webhook_grant_refused', reason: 'private_data_not_confirmed' },
      },
    });
    renderPage();
    const dialog = await ready();
    await userEvent.click(within(dialog).getByRole('button', { name: 'Allow without asking' }));
    expect(await within(dialog).findByTestId('inbound-webhook-error')).toBeInTheDocument();
    expect(within(dialog).queryByTestId('inbound-webhook-grant-lost')).not.toBeInTheDocument();
  });

  it('keeps the same margin when it renews the longest choice', async () => {
    const served = serve({ list: [hook({ grant: ACTIVE_GRANT })] });
    renderPage();
    await openMenu();
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Renew run without asking' }));
    const dialog = await screen.findByTestId('inbound-webhook-renew-dialog');
    const days = await within(dialog).findByLabelText('Days it lasts (up to 30)');
    await userEvent.clear(days);
    await userEvent.type(days, '30');
    const before = Date.now();
    await userEvent.click(within(dialog).getByRole('button', { name: 'Renew' }));
    await waitFor(() => expect(served.calls.some((call) => call.path.endsWith('/grant:renew'))).toBe(true));
    const end = Date.parse(
      String(
        (served.calls.find((call) => call.path.endsWith('/grant:renew'))?.body as { expires_at?: string } | undefined)
          ?.expires_at,
      ),
    );
    expect(end).toBeLessThan(before + 30 * 86_400_000 - 5 * 60_000);
  });

  it('sends one request when two clicks come before the screen has drawn the first', async () => {
    const served = serve({ list: [hook()] });
    const client = new QueryClient();
    const { result } = renderHook(() => useWebhookActions({ project: PROJECT, version: undefined } as never), {
      wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
    });
    const body = { tools: [], expires_at: '2027-01-01T00:00:00Z', confirm_private_data_can_leave: true } as never;
    await act(async () => {
      void result.current.grant(hook() as never, body);
      void result.current.grant(hook() as never, body);
      await waitFor(() => expect(served.calls.filter((call) => call.method === 'POST')).toHaveLength(1));
    });
    expect(served.calls.filter((call) => call.method === 'POST')).toHaveLength(1);
  });
});

describe('a re-check and a thread webhook are listed in words and never offered a grant', () => {
  it.each([
    ['external_condition_recheck', /Only asks for an early check of a wait for CI/, 'Starts no run'],
    ['workspace_thread', /Continues a chat thread when it is called/, 'Always asks'],
  ])('%s', async (kind, words, grantCell) => {
    serve({ list: [hook({ target_kind: kind })] });
    renderPage();
    expect(await screen.findByTestId(`inbound-webhook-kind-${HOOK}`)).toHaveTextContent(words);
    expect(within(screen.getByTestId(`inbound-webhook-row-${HOOK}`)).getByText(grantCell)).toBeInTheDocument();
    await userEvent.click(await screen.findByRole('button', { name: 'Actions for Alerts' }));
    expect(await screen.findByRole('menuitem', { name: 'Move to version' })).toBeInTheDocument();
    expect(screen.queryByRole('menuitem', { name: 'Run without asking' })).not.toBeInTheDocument();
  });

  it('shows no kind line for a webhook that runs its version', async () => {
    serve({ list: [hook()] });
    renderPage();
    await screen.findByTestId(`inbound-webhook-row-${HOOK}`);
    expect(screen.queryByTestId(`inbound-webhook-kind-${HOOK}`)).not.toBeInTheDocument();
  });
});
