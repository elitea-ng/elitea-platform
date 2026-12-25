/**
 * Every admin list that pages by limit and offset draws `AdminPager` and asks
 * the server for the next page (issue 4198). One test per page: the pager
 * shows the server's total, and Next requests the next offset and shows the
 * rows of that page. Below, what the pages share: a filter goes back to the
 * first page, and a page past the end recovers.
 *
 * Models and pricing has its own file (`../LlmProxyModelsPaging.test.tsx`).
 */
import type { ReactElement } from 'react';

import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import {
  getListAdminAgentRegistryResponseMock,
  getListAdminAuthUsersResponseMock,
  getListAdminConnectorRequestsResponseMock,
  getListAdministrationAccessTokensResponseMock,
  getListBackgroundJobsResponseMock,
  getListCredentialInventoryResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { AccessTokens } from '../AccessTokens';
import { AdminScimGroupBindingsEditor } from '../AdminScimGroupBindingsEditor';
import { AdminAgentRegistry } from '../AgentRegistry';
import { AdminAppRequests } from '../AppRequests';
import { AdminBudgets } from '../Budgets';
import { AdminConnectorRequests } from '../ConnectorRequests';
import { AdminCredentialInventory } from '../CredentialInventory';
import { LlmProxyLogsPanel } from '../LlmProxyLogsPanel';
import { LlmProxyUsagePanel } from '../LlmProxyUsagePanel';
import { AdminProjects } from '../Projects';
import { AdminTasks } from '../Tasks';
import { AdminUsers } from '../Users';
import { renderAdminRoute } from './testRouter';
import { guid } from '@/test/guid';

const T = testTimeout(30_000);

type Row = Readonly<Record<string, unknown>>;

interface PagedList {
  readonly page: string;
  readonly url: string;
  readonly element: () => ReactElement;
  readonly pager: string;
  readonly pageSize: number;
  /** The prefix of `limit` and `offset`; the Usage breakdowns have one each. */
  readonly prefix?: string;
  /** The row at `index`, showing `rowName(index)` somewhere. */
  readonly row: (index: number) => Row;
  readonly body: (rows: readonly Row[], total: number) => Row;
}

/** No row name is a part of another one. */
const rowName = (index: number): string => `row-${String(index).padStart(4, '0')}`;

/** The contract's registry row; the mock also answers the CSV form, a string. */
function registryRow(): Row {
  for (;;) {
    const body = getListAdminAgentRegistryResponseMock();
    if (typeof body !== 'string') return { ...body.rows[0] };
  }
}

const rowsBody = (rows: readonly Row[], total: number): Row => ({ rows, total });

const slice = (index: number): Row => ({
  key: rowName(index), label: rowName(index), detail: 'd', requests: 1,
  prompt_tokens: 1, completion_tokens: 1, total_tokens: 2, cost_usd: 1,
});

function usage(section: 'models' | 'projects' | 'members'): PagedList {
  return {
    page: `LLM usage, ${section}`,
    url: '*/admin/gateway/usage',
    element: () => <LlmProxyUsagePanel />,
    pager: `llm-proxy-usage-${section}-pager`,
    pageSize: 25,
    prefix: `${section}_`,
    row: slice,
    body: (rows, total) => ({
      window: '24h', totals: {}, daily: [], retention_days: 400,
      models: [], projects: [], members: [], models_total: 0, projects_total: 0, members_total: 0,
      [section]: rows, [`${section}_total`]: total,
    }),
  };
}

const LISTS: readonly PagedList[] = [
  {
    page: 'Users', url: '*/admin/auth_users/administration', element: () => <AdminUsers />,
    pager: 'admin-users-pager', pageSize: 20,
    row: (index) => ({ ...getListAdminAuthUsersResponseMock().rows[0], id: guid(index + 1), name: rowName(index), email: `u${String(index)}@example.com` }),
    body: (rows, total) => ({ rows, total, counts: { platform: total, system: 0 } }),
  },
  {
    page: 'Projects', url: '*/admin/projects/administration', element: () => <AdminProjects />,
    pager: 'admin-projects-pager', pageSize: 20,
    row: (index) => ({
      id: index + 1, name: rowName(index), owner_id: '00000007-0000-4000-8001-000000000000', owner_name: 'Ada', admin_names: [], status: 'active',
      suspended: false, create_success: true, is_personal: false,
    }),
    body: (rows, total) => ({ rows, total, counts: { team: total, personal: 0 } }),
  },
  {
    page: 'App and project requests', url: '*/admin/moderation_statuses/administration', element: () => <AdminAppRequests />,
    pager: 'admin-app-requests-pager', pageSize: 20,
    row: (index) => ({
      id: guid(index + 1), user_id: '00000001-0000-4000-8001-000000000000', user_email: 'ada@example.com', project_id: '00000001-0000-4000-8001-000000000000', issue_type: 'Wikis', entity_id: 'wikis',
      description: rowName(index), status: 'pending', rejection_comment: null,
      created_at: '2026-08-01 09:00:00', updated_at: '2026-08-01 09:00:00',
    }),
    body: rowsBody,
  },
  {
    page: 'Tasks', url: '*/admin/background_jobs/administration', element: () => <AdminTasks refetchInterval={false} />,
    pager: 'admin-tasks-pager', pageSize: 50,
    row: (index) => ({ ...getListBackgroundJobsResponseMock().rows[0], task_id: rowName(index) }),
    body: (rows, total) => ({ rows, total, truncated: false }),
  },
  {
    page: 'Access tokens', url: '*/admin/access/tokens', element: () => <AccessTokens />,
    pager: 'admin-access-tokens-pager', pageSize: 50,
    row: (index) => ({ ...getListAdministrationAccessTokensResponseMock().rows[0], id: index + 1, name: rowName(index) }),
    body: rowsBody,
  },
  {
    page: 'Credential inventory', url: '*/admin/credential_inventory', element: () => <AdminCredentialInventory />,
    pager: 'credential-inventory-pager', pageSize: 100,
    row: (index) => ({ ...getListCredentialInventoryResponseMock().rows[0], credential_id: String(index), name: rowName(index) }),
    body: (rows, total) => ({ rows, total, stale_after_days: 90, stale_action: 'flag' }),
  },
  {
    page: 'Agent registry', url: '*/admin/agent_registry', element: () => <AdminAgentRegistry />,
    pager: 'agent-registry-pager', pageSize: 100,
    row: (index) => ({ ...registryRow(), application_id: index + 1, application_name: rowName(index) }),
    body: rowsBody,
  },
  {
    page: 'Connector requests', url: '*/admin/connector_requests', element: () => <AdminConnectorRequests />,
    pager: 'connector-requests-pager', pageSize: 50,
    row: (index) => ({ ...getListAdminConnectorRequestsResponseMock().rows[0], id: index + 1, target: rowName(index) }),
    body: rowsBody,
  },
  {
    page: 'LLM logs', url: '*/admin/gateway/logs', element: () => <LlmProxyLogsPanel />,
    pager: 'llm-logs-pager', pageSize: 100,
    row: (index) => ({
      id: String(index + 1), occurred_at: '2026-08-24T10:00:00Z', project_id: '00000007-0000-4000-8001-000000000000', user_id: '00000001-0000-4000-8001-000000000000', route: '/llm', method: 'POST',
      status: 200, duration_ms: 1, provider: 'openai', model: rowName(index), streaming: false, error_code: '',
      prompt_tokens: 1, completion_tokens: 1,
    }),
    body: (rows, total) => ({
      items: rows, total, window: '24h', retention_days: 92,
      summary: { requests: total, failed: 0, median_ms: 1, p95_ms: 1 },
    }),
  },
  usage('models'),
  usage('projects'),
  usage('members'),
  {
    page: 'Budgets', url: '*/elitea_core/project_budgets/administration', element: () => <AdminBudgets />,
    pager: 'admin-budgets-pager', pageSize: 20,
    row: (index) => ({
      project_id: index + 1, name: rowName(index), display_name: rowName(index), owner_name: 'Ada', owner_email: 'ada@example.com',
      is_personal: false, monthly_limit: null, effective_limit: null, limit_source: 'none', currency: 'USD', enabled: true,
      warning_pct: 80, spend: 0, remaining: null, percent_used: null, spend_available: true, period: '202608',
    }),
    body: (rows, total) => ({ rows, total, counts: { team: total, personal: 0 } }),
  },
  {
    page: 'SCIM group bindings', url: '*/admin/scim_group_bindings/administration', element: () => <AdminScimGroupBindingsEditor />,
    pager: 'admin-scim-group-bindings-paging', pageSize: 100,
    row: (index) => ({
      id: String(index + 1), display_name: rowName(index), project_id: '00000001-0000-4000-8001-000000000000', project_name: 'P', role_name: 'viewer', members: [],
    }),
    body: (rows, total) => ({ bindings: rows, total }),
  },
];

let requests: URLSearchParams[] = [];

/** Serves `total()` rows of `list` page by page, and records what was asked. */
function serve(list: PagedList, total: () => number, body: PagedList['body'] = list.body): void {
  const prefix = list.prefix ?? '';
  server.use(
    http.get(list.url, ({ request }) => {
      const params = new URL(request.url).searchParams;
      requests.push(params);
      const limit = Number(params.get(`${prefix}limit`));
      const offset = Number(params.get(`${prefix}offset`));
      const count = Math.max(0, Math.min(limit, total() - offset));
      return HttpResponse.json(body(Array.from({ length: count }, (_, index) => list.row(offset + index)), total()));
    }),
  );
}

function listOf(page: string): PagedList {
  const list = LISTS.find((candidate) => candidate.page === page);
  if (list === undefined) throw new Error(`no paged list ${page}`);
  return list;
}

const lastRequest = (name: string): string | null | undefined => requests.at(-1)?.get(name);

beforeEach(() => {
  requests = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/admin/connector_inventory', () => HttpResponse.json({ in_use: 0, without_approval: 0, connectors: [] })),
    http.get('*/admin/gateway/status', () => HttpResponse.json({ reachable: false })),
    http.get('*/admin/permissions/administration/administration', () => HttpResponse.json({ total: 0, rows: [], roles: [] })),
    http.get('*/admin/scim_group_bindings/administration/administration_roles', () =>
      HttpResponse.json({ caller_may_bind: false, roles: [] }),
    ),
  );
});

afterEach(() => {
  resetGeneratedClient();
  window.history.replaceState(null, '', '/');
});

describe('the paged admin lists', () => {
  it.each(LISTS)('$page: shows the pager and asks for the next offset', async (list) => {
    const total = list.pageSize + 3;
    const prefix = list.prefix ?? '';
    serve(list, () => total);
    renderAdminRoute(list.element());

    const pager = await screen.findByTestId(list.pager);
    expect(pager).toHaveTextContent(`1–${String(list.pageSize)} of ${String(total)}`);
    expect(await screen.findByText(rowName(0), { exact: false })).toBeInTheDocument();
    expect(within(pager).getByRole('button', { name: 'Previous' })).toBeDisabled();

    await userEvent.click(within(pager).getByRole('button', { name: 'Next' }));

    expect(await screen.findByText(rowName(list.pageSize), { exact: false })).toBeInTheDocument();
    expect(screen.queryByText(rowName(0), { exact: false })).not.toBeInTheDocument();
    expect(requests.some((params) => params.get(`${prefix}offset`) === String(list.pageSize) && params.get(`${prefix}limit`) === String(list.pageSize))).toBe(true);
    expect(screen.getByTestId(list.pager)).toHaveTextContent(`${String(list.pageSize + 1)}–${String(total)} of ${String(total)}`);
    expect(within(screen.getByTestId(list.pager)).getByRole('button', { name: 'Next' })).toBeDisabled();
  }, T);

  it.each(LISTS)('$page: goes back to a page that exists when the rows of a later one went away', async (list) => {
    let total = list.pageSize + 3;
    serve(list, () => total);
    renderAdminRoute(list.element());
    const pager = await screen.findByTestId(list.pager);

    total = 2;
    await userEvent.click(within(pager).getByRole('button', { name: 'Next' }));

    // The first page stays on screen while the next one loads, with the same row
    // names, so the settled state is asserted as one: a row found on its own can
    // be the old one, about to go.
    const offsetParam = `${list.prefix ?? ''}offset`;
    await waitFor(() => {
      expect(requests.some((params) => params.get(offsetParam) === String(list.pageSize))).toBe(true);
      expect(lastRequest(offsetParam)).toBe('0');
      expect(screen.queryByTestId(list.pager)).not.toBeInTheDocument();
      expect(screen.getByText(rowName(1), { exact: false })).toBeInTheDocument();
      expect(screen.queryByText(rowName(2), { exact: false })).not.toBeInTheDocument();
    });
  }, T);
});

describe('a filter goes back to the first page', () => {
  /** Renders the page, goes to its second page, and returns the pager's test id. */
  async function openSecondPage(page: string): Promise<void> {
    const list = listOf(page);
    serve(list, () => list.pageSize * 3);
    renderAdminRoute(list.element());
    await userEvent.click(within(await screen.findByTestId(list.pager)).getByRole('button', { name: 'Next' }));
    await waitFor(() => expect(lastRequest(`${list.prefix ?? ''}offset`)).toBe(String(list.pageSize)));
  }

  it.each([
    { page: 'Users', field: 'admin-users-search' },
    { page: 'Projects', field: 'admin-projects-search' },
    { page: 'App and project requests', field: 'admin-app-requests-search' },
    { page: 'Budgets', field: 'admin-budgets-search' },
    { page: 'Credential inventory', field: 'credential-inventory-filter-project', value: '7' },
    { page: 'Agent registry', field: 'agent-registry-filter-project', value: '7' },
    { page: 'LLM logs', field: 'llm-logs-model' },
  ])('$page', async ({ page, field, value }) => {
    await openSecondPage(page);
    const host = screen.getByTestId(field);
    await userEvent.type(host instanceof HTMLInputElement ? host : within(host).getByRole('textbox'), value ?? 'a');
    await waitFor(() => expect(lastRequest('offset')).toBe('0'));
  }, T);

  it('Tasks', async () => {
    await openSecondPage('Tasks');
    await userEvent.click(screen.getByLabelText('Kind'));
    await userEvent.click(await screen.findByRole('option', { name: 'agent' }));
    await waitFor(() => expect(lastRequest('kind')).toBe('agent'));
    expect(lastRequest('offset')).toBe('0');
  }, T);

  it('Connector requests', async () => {
    await openSecondPage('Connector requests');
    await userEvent.click(screen.getByRole('combobox', { name: 'State' }));
    await userEvent.click(await screen.findByRole('option', { name: 'approved' }));
    await waitFor(() => expect(lastRequest('state')).toBe('approved'));
    expect(lastRequest('offset')).toBe('0');
  }, T);

  it('LLM usage: a new window starts every breakdown over', async () => {
    await openSecondPage('LLM usage, projects');
    await userEvent.click(screen.getByRole('combobox', { name: 'Usage window' }));
    await userEvent.click(await screen.findByRole('option', { name: '7d' }));
    await waitFor(() => expect(lastRequest('window')).toBe('7d'));
    expect(lastRequest('projects_offset')).toBe('0');
  }, T);
});

describe('what one page needs of the pager', () => {
  it('Tasks: a page past the end answers a total of zero and goes back to the first page', async () => {
    const tasks = listOf('Tasks');
    window.history.replaceState(null, '', '/?offset=500');
    // The count is a window function over the page's rows: none, so zero.
    serve(tasks, () => 60, (rows, total) => ({ rows, total: rows.length === 0 ? 0 : total, truncated: false }));
    renderAdminRoute(tasks.element());

    expect(await screen.findByText(rowName(0), { exact: false })).toBeInTheDocument();
    expect(requests.map((params) => params.get('offset'))).toEqual(['500', '0']);
    expect(screen.getByTestId('admin-tasks-pager')).toHaveTextContent('1–50 of 60');
  }, T);

  it('LLM usage: paging one breakdown leaves the others where they are', async () => {
    const members = listOf('LLM usage, members');
    serve(members, () => 60);
    renderAdminRoute(members.element());
    await userEvent.click(within(await screen.findByTestId(members.pager)).getByRole('button', { name: 'Next' }));
    await waitFor(() => expect(lastRequest('members_offset')).toBe('25'));
    expect(lastRequest('models_offset')).toBe('0');
    expect(lastRequest('projects_offset')).toBe('0');
  }, T);

  it('LLM logs: pages forward and back when the server could not count the window', async () => {
    const logs = listOf('LLM logs');
    serve(logs, () => 130, (rows) => ({
      items: rows, window: '24h', retention_days: 92, summary_error: 'timeout',
      summary: { requests: 0, failed: 0, median_ms: 0, p95_ms: 0 },
    }));
    renderAdminRoute(logs.element());

    const pager = await screen.findByTestId(logs.pager);
    expect(pager).toHaveTextContent('1–100');
    expect(pager).not.toHaveTextContent('of');
    await userEvent.click(within(pager).getByRole('button', { name: 'Next' }));
    expect(await screen.findByText(rowName(100))).toBeInTheDocument();
    // Thirty rows are less than a page, so this is the end.
    expect(within(screen.getByTestId(logs.pager)).getByRole('button', { name: 'Next' })).toBeDisabled();
    await userEvent.click(within(screen.getByTestId(logs.pager)).getByRole('button', { name: 'Previous' }));
    expect(await screen.findByText(rowName(0))).toBeInTheDocument();
  }, T);

  it('a filter value the page does not know is dropped from the address', async () => {
    const registry = listOf('Agent registry');
    window.history.replaceState(null, '', '/?tier=nonsense&state=certified');
    serve(registry, () => 1);
    renderAdminRoute(registry.element());
    expect(await screen.findByText(rowName(0), { exact: false })).toBeInTheDocument();
    expect(requests[0]?.has('tier')).toBe(false);
    expect(requests[0]?.get('state')).toBe('certified');
  }, T);
});
