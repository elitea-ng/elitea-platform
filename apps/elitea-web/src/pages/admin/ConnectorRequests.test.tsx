/**
 * Console › Connector requests (ADR-0044 decision 1, #1501): the queue shows
 * what an approver judges, approve sends an optional reason, reject needs
 * one, and the server's refusal (self-approval) is shown in its words. The
 * on-ramp to approved_only shows the connectors in use without approval and
 * creates requests for them.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import type { ConnectorRequest } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AdminConnectorRequests } from './ConnectorRequests';
import { renderAdminRoute } from './__tests__/testRouter';
import { enabledWriteControls, findViewOnlyNotice, serveConsoleLevel } from './__tests__/viewOnly';

const ROW: ConnectorRequest = {
  id: '00000005-0000-4000-8001-000000000000',
  project_id: '00000012-0000-4000-8001-000000000000',
  target_kind: 'toolkit_type',
  target: 'jira',
  toolkit_type: 'jira',
  platform_wide: false,
  project_ids: ['00000012-0000-4000-8001-000000000000'],
  tools: [{ name: 'search_issues', category: 'read' }],
  egress_hosts: ['jira.example.com'],
  data_classes: ['internal'],
  justification: 'Support triage',
  state: 'submitted',
  origin: 'user',
  requested_by: '00000011-0000-4000-8001-000000000000',
  created_by: null,
  requester_name: 'Alice',
  requester_email: 'alice@example.com',
  decided_by: null,
  decision_reason: '',
  attestation_id: null,
  created_at: '2026-10-29T09:00:00Z',
  updated_at: '2026-10-29T09:00:00Z',
  submitted_at: '2026-10-29T09:00:00Z',
  decided_at: null,
};

let decisions: { path: string; body: unknown }[];
let queries: string[];
let inventoryPosts: number;

beforeEach(() => {
  decisions = [];
  queries = [];
  inventoryPosts = 0;
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/console/connector_inventory', () =>
      HttpResponse.json({
        in_use: 3,
        without_approval: inventoryPosts === 0 ? 2 : 0,
        connectors: [],
      }),
    ),
    http.post('*/console/connector_inventory/requests', () => {
      inventoryPosts += 1;
      return HttpResponse.json({
        created: 2,
        skipped: 1,
        requests: [{ ...ROW, id: '00000009-0000-4000-8001-000000000000', origin: 'inventory', requested_by: null, created_by: '00000012-0000-4000-8001-000000000000' }],
        skipped_connectors: [{ target_kind: 'toolkit_type', target: 'github', reason: 'covered' }],
        failed: [{ target_kind: 'custom_mcp', target: 'https://odd.example/mcp', reason: 'a target is required' }],
      });
    }),
    http.get('*/console/connector_requests', ({ request }) => {
      queries.push(new URL(request.url).searchParams.get('state') ?? '');
      return HttpResponse.json({ total: 1, rows: [ROW] });
    }),
    http.post('*/console/connector_requests/:id/approve', async ({ request }) => {
      decisions.push({ path: new URL(request.url).pathname, body: await request.json() });
      return HttpResponse.json({ request: { ...ROW, state: 'approved' }, granted_projects: [12], egress_hosts: ['jira.example.com'] });
    }),
    http.post('*/console/connector_requests/:id/reject', async ({ request }) => {
      decisions.push({ path: new URL(request.url).pathname, body: await request.json() });
      return HttpResponse.json(
        { error: 'self_approval_refused', code: 'self_approval_refused', message: 'You made this request, so another approver must decide it.' },
        { status: 403 },
      );
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
  // The list keeps its filters and page in the address: do not leak them into the next test.
  window.history.replaceState(null, '', '/');
});

describe('AdminConnectorRequests', () => {
  it('lists the submitted requests with what an approver judges', async () => {
    renderAdminRoute(<AdminConnectorRequests />);
    const row = await screen.findByTestId('connector-request-row-00000005-0000-4000-8001-000000000000');
    expect(row).toHaveTextContent('jira');
    expect(row).toHaveTextContent('Alice');
    expect(row).toHaveTextContent('search_issues · read');
    expect(row).toHaveTextContent('jira.example.com');
    expect(row).toHaveTextContent('internal');
    expect(queries[0]).toBe('submitted');
  });

  it('puts the filter at the start of the bar and the button, with its count, at the end', async () => {
    renderAdminRoute(<AdminConnectorRequests />);
    const bar = await screen.findByTestId('admin-toolbar');
    expect(bar).toContainElement(screen.getByTestId('connector-requests-state'));
    expect(bar).toContainElement(screen.getByTestId('connector-inventory-create'));
    expect(bar).toContainElement(await screen.findByTestId('connector-inventory-count'));
    const order = [...bar.querySelectorAll('[data-testid="connector-requests-state"], [data-testid="connector-inventory-create"]')];
    expect(order[0]).toBe(screen.getByTestId('connector-requests-state'));
  });

  it('counts the connectors in use without approval and creates requests for them', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConnectorRequests />);
    expect(await screen.findByTestId('connector-inventory-count')).toHaveTextContent(
      '2 of 3 connectors in use have no approved request.',
    );
    await user.click(screen.getByTestId('connector-inventory-create'));
    expect(await screen.findByTestId('connector-inventory-created')).toHaveTextContent('Created 2 request(s); 1 connector(s)');
    expect(screen.getByTestId('connector-inventory-failed')).toHaveTextContent(
      'https://odd.example/mcp: a target is required',
    );
    expect(inventoryPosts).toBe(1);
    await waitFor(() => expect(screen.getByTestId('connector-inventory-create')).toBeDisabled());
  });

  it('shows an inventory request as created from the connectors in use', async () => {
    server.use(
      http.get('*/console/connector_requests', () =>
        HttpResponse.json({
          total: 1,
          rows: [{ ...ROW, origin: 'inventory', requested_by: null, created_by: '00000012-0000-4000-8001-000000000000', requester_name: 'Bob' }],
        }),
      ),
    );
    renderAdminRoute(<AdminConnectorRequests />);
    expect(await screen.findByTestId('connector-request-row-00000005-0000-4000-8001-000000000000')).toHaveTextContent('Connectors in use (created by Bob)');
  });

  it('approves with an optional reason', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConnectorRequests />);
    await user.click(await screen.findByTestId('connector-request-approve-00000005-0000-4000-8001-000000000000'));
    await user.click(screen.getByTestId('connector-request-confirm'));
    await waitFor(() => expect(decisions).toHaveLength(1));
    expect(decisions[0]).toEqual({ path: '/api/v2/console/connector_requests/00000005-0000-4000-8001-000000000000/approve', body: {} });
  });

  it('needs a reason to reject and shows the server’s refusal', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminConnectorRequests />);
    await user.click(await screen.findByTestId('connector-request-reject-00000005-0000-4000-8001-000000000000'));
    const confirm = screen.getByTestId('connector-request-confirm');
    expect(confirm).toBeDisabled();
    await user.type(screen.getByTestId('connector-request-reason'), 'Not needed');
    await user.click(confirm);
    expect(await screen.findByText('You made this request, so another approver must decide it.')).toBeInTheDocument();
    expect(decisions[0]?.body).toEqual({ reason: 'Not needed' });
  });
});

// Read-only mode (R3.4b, issue 2613): at the read level of `connector-requests` the
// notice shows and every write is disabled, not hidden.
describe('view only', () => {
  it('disables the writes at the read level and keeps the listing', async () => {
    serveConsoleLevel('read', 'connector-requests');
    renderAdminRoute(<AdminConnectorRequests />);
    await screen.findByTestId('connector-request-row-00000005-0000-4000-8001-000000000000');
    await findViewOnlyNotice();
    await waitFor(() => expect(screen.getByTestId('connector-request-approve-00000005-0000-4000-8001-000000000000')).toBeDisabled());
    expect(screen.getByTestId('connector-request-reject-00000005-0000-4000-8001-000000000000')).toBeDisabled();
    expect(screen.getByTestId('connector-inventory-create')).toBeDisabled();
    expect(enabledWriteControls()).toEqual([]);
  });
});
