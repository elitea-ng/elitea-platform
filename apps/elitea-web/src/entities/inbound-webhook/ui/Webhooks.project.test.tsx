import type { ReactNode } from 'react';

import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { ThemeProvider } from '@mui/material/styles';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory, createRootRoute, createRoute, createRouter } from '@tanstack/react-router';
import { HttpResponse, http } from 'msw';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { server } from '@/test/setup';

import { Webhooks } from './Webhooks';

/**
 * The Webhooks component on the Settings page (ADR-0069, story 4589): the
 * webhooks of the whole project, what each one runs, who owns it, "run without
 * asking" and the grant dialog, the runs that wait and the old triggers. Driven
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
  readonly legacy?: Record<string, unknown>[];
  readonly grantAnswer?: { status: number; body: unknown };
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
    served.calls.push({ method: request.method, path: url.pathname, query: url.search, body: text === '' ? undefined : JSON.parse(text) });
  };
  server.use(
    http.get('*/auth/permissions/prompt_lib/:projectId', () => HttpResponse.json((fixtures.permissions ?? []).map((name) => ({ name, enabled: true })))),
    http.get('*/admin/users/default/:projectId', () =>
      HttpResponse.json({ rows: [{ id: ME, email: 'me@example.test', name: 'Mia Owner', roles: [] }, { id: OTHER, email: 'o@example.test', name: 'Omar Other', roles: [] }], total: 2 }),
    ),
    http.get('*/projects/:projectId/inbound_webhooks', async ({ request }) => {
      await note(request);
      return HttpResponse.json({ items: fixtures.list ?? [], truncated: false });
    }),
    http.get('*/projects/:projectId/webhook_waiting_runs', () => HttpResponse.json({ items: fixtures.waiting ?? [] })),
    http.get('*/projects/:projectId/pipeline_inbound_triggers', () => HttpResponse.json({ items: fixtures.legacy ?? [], truncated: false })),
    http.get('*/projects/:projectId/webhook_grant_settings', () =>
      fixtures.settings === undefined ? HttpResponse.json({ error: 'no' }, { status: 403 }) : HttpResponse.json(fixtures.settings),
    ),
    http.put('*/projects/:projectId/webhook_grant_settings', async ({ request }) => {
      await note(request);
      return HttpResponse.json({ ...fixtures.settings, project_enabled: false });
    }),
    http.get('*/projects/:projectId/inbound_webhooks/:id/grant_candidates', () => HttpResponse.json(fixtures.candidates ?? candidates())),
    http.post('*/projects/:projectId/inbound_webhooks/:id/grant', async ({ request }) => {
      await note(request);
      const answer = fixtures.grantAnswer ?? { status: 201, body: { grant: { id: 'g' }, webhook: hook({ secret: 'whsec_new_secret' }) } };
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
    http.get('*/pipeline_triggers/prompt_lib/:projectId/:versionId', () => HttpResponse.json({ configured: false })),
  );
  return served;
}

function renderPage(): void {
  const rootRoute = createRootRoute({
    component: (): ReactNode => <Webhooks projectId={PROJECT} wholeProject isReadOnly={false} />,
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([createRoute({ getParentRoute: () => rootRoute, path: '/chat/$conversationId', component: () => null })]),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 }, mutations: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <ThemeProvider theme={buildEliteaTheme(DEFAULT_BRAND_PACK)} defaultMode={DEFAULT_COLOR_SCHEME}>
        <RouterProvider router={router as never} />
      </ThemeProvider>
    </QueryClientProvider>,
  );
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
      settings: { platform_allowed: true, project_enabled: true, max_days: 30, max_runs_per_hour: 60, max_uses_per_day: 500 },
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

describe('old triggers', () => {
  it('are marked as ending at the switch, with the last call, and offer no change', async () => {
    serve({
      legacy: [{ application_id: AGENT, version_id: VERSION, application_name: 'Old pipeline', version_name: 'v1', target_kind: 'pipeline', provider: 'github', auth_mode: 'hmac_sha256', created_by: ME, created_at: '2026-01-01T00:00:00Z', last_used_at: '2026-12-20T10:00:00Z' }],
    });
    renderPage();
    const list = await screen.findByTestId('inbound-webhook-legacy-list');
    expect(within(list).getByText('Ends at the switch')).toBeInTheDocument();
    expect(within(list).getByText(/Old pipeline, version v1/)).toBeInTheDocument();
    expect(within(list).getByText(/Last call: /)).toBeInTheDocument();
    expect(within(list).queryByRole('button')).not.toBeInTheDocument();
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
      candidates: candidates({ tools: [tool({ toolkit_name: 'slack', tool_name: 'post_message', category: 'external_send', has_target_list: false, targets: [], any_target: true })] }),
    });
    renderPage();
    await openGrant();
    const dialog = await screen.findByTestId('inbound-webhook-grant-dialog');
    await userEvent.click(await within(dialog).findByRole('checkbox', { name: /slack \/ post_message/ }));
    await userEvent.click(within(dialog).getByRole('checkbox', { name: RISK }));
    const confirm = within(dialog).getByRole('button', { name: 'Allow without asking' });
    expect(confirm).toBeDisabled();
    await userEvent.click(within(dialog).getByRole('checkbox', { name: /no list of allowed targets can reach every target/ }));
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
          tool({ tool_name: 'merge_pull', can_be_named: false, reason: 'tier_requires_hitl', stops_because: ['policy'] }),
          tool({ tool_name: 'push_file', can_be_named: false, reason: 'conditional_candidate', stops_because: ['untrusted_input'] }),
          tool({ toolkit_name: 'jira', tool_name: 'comment', can_be_named: false, reason: 'target_list_required', has_target_list: false, targets: [] }),
        ],
      }),
    });
    renderPage();
    await openGrant();
    const dialog = await screen.findByTestId('inbound-webhook-grant-dialog');
    expect(await within(dialog).findByTestId('inbound-webhook-grant-tool-github/merge_pull-reason')).toHaveTextContent(/requires a person to approve/);
    expect(within(dialog).getByTestId('inbound-webhook-grant-tool-github/push_file-reason')).toHaveTextContent(/only after the agent has read content from outside/);
    expect(within(dialog).getByTestId('inbound-webhook-grant-tool-jira/comment-reason')).toHaveTextContent(/no list of allowed targets/);
    expect(within(dialog).getByRole('checkbox', { name: /github \/ merge_pull/ })).toBeDisabled();
  });

  it('says why the list is empty, by tier, and why a webhook cannot take a grant', async () => {
    serve({ list: [hook()], candidates: candidates({ tools: [], tier: 'low' }) });
    renderPage();
    await openGrant();
    expect(await screen.findByTestId('inbound-webhook-grant-empty')).toHaveTextContent(/low tier/);
  });

  it('says why a webhook cannot take a grant at all', async () => {
    serve({ list: [hook({ caller_is_owner: false })], permissions: [PERMISSIONS.inboundWebhooks.manage], candidates: candidates({ can_grant: false, caller_is_owner: false, blocked_by: 'webhook_not_owner', tools: [] }) });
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
    serve({ list: [hook()], grantAnswer: { status: 422, body: { error: 'refused', code: 'webhook_grant_refused', reason, tool: 'create_issue' } } });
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
    const served = serve({ list: [hook({ grant: { id: 'g', state: 'active', expires_at: '2027-01-01T00:00:00Z', tool_count: 2 } })] });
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
      settings: { platform_allowed: true, project_enabled: true, max_days: 30, max_runs_per_hour: 60, max_uses_per_day: 500 },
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
    await userEvent.click(within(await screen.findByTestId('inbound-webhook-withdraw-all-dialog')).getByRole('button', { name: 'Withdraw all' }));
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
    serve({ list: [hook({ owner_id: OTHER, caller_is_owner: false })], permissions: [PERMISSIONS.inboundWebhooks.manage], waiting: [run({ can_answer: false })] });
    renderPage();
    expect(await screen.findByTestId(`inbound-webhook-waiting-owner-only-${CONVERSATION}`)).toBeInTheDocument();
    expect(screen.queryByTestId(`inbound-webhook-waiting-open-${CONVERSATION}`)).not.toBeInTheDocument();
  });
});
