import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { getGetApplicationMockHandler, getPreviewDelegationGrantMockHandler } from '@/shared/api/generated/applications/applications.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import type { DelegationGrant, DelegationItem, DelegationPreview } from '@/shared/api/generated/model';
import { server } from '@/test/setup';

import { renderWithProviders } from '../__tests__/testUtils';

import { DelegationGrantStatus } from './DelegationGrantStatus';

const GIT: DelegationItem = { kind: 'toolkit', name: 'toolkit:00000012-0000-4000-8001-000000000000' };
const GIT_PUSH: DelegationItem = { kind: 'tool', name: 'push', toolkit: 'toolkit:00000012-0000-4000-8001-000000000000' };
const DB: DelegationItem = { kind: 'toolkit', name: 'toolkit:00000013-0000-4000-8001-000000000000' };

function grant(overrides: Partial<DelegationGrant> = {}): DelegationGrant {
  return {
    id: '00000005-0000-4000-8001-000000000000',
    caller_application_id: '00000042-0000-4000-8001-000000000000',
    callee_application_id: '00000007-0000-4000-8001-000000000000',
    edge_kind: 'agent_tool',
    callee_version_id: '00000100-0000-4000-8001-000000000000',
    state: 'pending',
    legacy: false,
    governed: false,
    origin: 'attach',
    digest: '',
    requested_digest: 'abc',
    items: [],
    requested_items: [GIT, GIT_PUSH, DB],
    omitted: [],
    created_at: '2026-11-17T10:00:00Z',
    updated_at: '2026-11-17T10:00:00Z',
    ...overrides,
  };
}

function preview(overrides: Partial<DelegationPreview> = {}): DelegationPreview {
  return {
    callee_application_id: '00000007-0000-4000-8001-000000000000',
    callee_version_id: '00000100-0000-4000-8001-000000000000',
    callee_name: 'Git specialist',
    digest: 'abc',
    items: [GIT, GIT_PUSH, DB],
    approvable: [GIT, GIT_PUSH, DB],
    withheld: [],
    closure: [],
    governed: false,
    ...overrides,
  };
}

function serve(body: DelegationPreview): { approvals: unknown[] } {
  const seen = { approvals: [] as unknown[] };
  server.use(getPreviewDelegationGrantMockHandler(body));
  server.use(
    getGetApplicationMockHandler({
      id: '00000007-0000-4000-8001-000000000000',
      name: 'Git specialist',
      description: '',
      icon: '',
      owner_id: 'user-1',
      created_at: '2026-01-01T00:00:00Z',
      versions: [],
      version_details: { id: '00000100-0000-4000-8001-000000000000', application_id: '00000007-0000-4000-8001-000000000000', name: 'base', status: 'draft', tools: [{ id: 1, tool_id: '00000012-0000-4000-8001-000000000000', name: 'Git', type: 'github' }], meta: {} },
    }),
  );
  server.use(
    http.post('*/elitea_core/delegation_grant/prompt_lib/:projectId/:applicationId/:grantId/approve', async ({ request }) => {
      const text = await request.text();
      seen.approvals.push(text === '' ? undefined : JSON.parse(text));
      return HttpResponse.json(grant({ state: 'approved' }));
    }),
  );
  server.use(http.get('*/elitea_core/delegation_grants/prompt_lib/:projectId/:applicationId', () => HttpResponse.json({ grants: [grant()] })));
  return seen;
}

function renderStatus(value: DelegationGrant, readOnly = false, deepLink?: { readonly onAutoOpened: () => void }) {
  return renderWithProviders(
    <DelegationGrantStatus
      projectId="proj-1"
      applicationId={'00000042-0000-4000-8001-000000000000'}
      grant={value}
      readOnly={readOnly}
      autoOpen={deepLink !== undefined}
      onAutoOpened={deepLink?.onAutoOpened}
    />,
  );
}

beforeEach(() => configureGeneratedClient({ baseUrl: '/api/v2' }));
afterEach(() => resetGeneratedClient());

describe('DelegationGrantStatus', () => {
  it.each([
    ['pending', grant(), 'Delegation not approved'],
    ['awaiting', grant({ governed: true, change_request_id: '00000009-0000-4000-8001-000000000000' }), 'Awaiting approval'],
    ['stale', grant({ state: 'stale' }), 'Needs re-approval'],
    ['approved', grant({ state: 'approved', items: [GIT, GIT_PUSH] }), 'Delegation approved'],
  ])('says %s on the row, with the Review delegation action', (view, value, label) => {
    renderStatus(value);

    expect(screen.getByTestId('delegation-grant-status')).toHaveAttribute('data-grant-state', view);
    expect(screen.getByText(label)).toBeVisible();
    expect(screen.getByRole('button', { name: 'Review delegation' })).toBeEnabled();
  });

  it('opens the review on arrival when the deep link names its edge, once, and tells the host to drop the link', async () => {
    serve(preview());
    const onAutoOpened = vi.fn();
    renderStatus(grant(), false, { onAutoOpened });

    expect(await screen.findByRole('dialog', { name: 'What Git specialist will be able to use' })).toBeVisible();
    expect(onAutoOpened).toHaveBeenCalledTimes(1);
  });

  it('approves a pending grant from the review, with what the person kept, and closes', async () => {
    const seen = serve(preview());
    renderStatus(grant());

    fireEvent.click(screen.getByRole('button', { name: 'Review delegation' }));
    const dialog = await screen.findByRole('dialog', { name: 'What Git specialist will be able to use' });
    expect(await within(dialog).findByRole('checkbox', { name: 'Git' })).toBeChecked();
    fireEvent.click(within(dialog).getByRole('checkbox', { name: 'Toolkit 00000013-0000-4000-8001-000000000000' }));
    fireEvent.click(within(dialog).getByRole('button', { name: 'Approve' }));

    await waitFor(() => expect(seen.approvals).toHaveLength(1));
    expect(seen.approvals[0]).toEqual({ items: [GIT, GIT_PUSH] });
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });

  it('opens a governed grant read-only: it says a different approver decides and offers no Approve', async () => {
    serve(preview({ governed: true }));
    renderStatus(grant({ governed: true, change_request_id: '00000009-0000-4000-8001-000000000000' }));

    fireEvent.click(screen.getByRole('button', { name: 'Review delegation' }));

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText(/A different approver decides this delegation/)).toBeVisible();
    expect(within(dialog).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument();
  });

  it('re-approves a stale grant against what the callee holds now', async () => {
    const seen = serve(preview());
    renderStatus(grant({ state: 'stale', items: [GIT, GIT_PUSH], requested_items: [GIT, GIT_PUSH], omitted: [], drift: { callee_version_id: '00000101-0000-4000-8001-000000000000', digest: 'd', added: [DB] } }));

    fireEvent.click(screen.getByRole('button', { name: 'Review delegation' }));

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText(/anything new is left out until it is approved again/)).toBeVisible();
    expect(await within(dialog).findByRole('checkbox', { name: 'Toolkit 00000013-0000-4000-8001-000000000000' })).toBeChecked();
    fireEvent.click(within(dialog).getByRole('button', { name: 'Re-approve' }));

    await waitFor(() => expect(seen.approvals).toHaveLength(1));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });

  it('shows a stale grant to a read-only viewer with what was approved and no action', async () => {
    serve(preview());
    renderStatus(grant({ state: 'stale', items: [GIT, GIT_PUSH], requested_items: [GIT, GIT_PUSH], omitted: [] }), true);

    fireEvent.click(screen.getByRole('button', { name: 'Review delegation' }));

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).queryByRole('checkbox', { name: 'Toolkit 00000013-0000-4000-8001-000000000000' })).not.toBeInTheDocument();
    expect(within(dialog).queryByRole('button', { name: 'Re-approve' })).not.toBeInTheDocument();
  });

  it('lets a read-only viewer look but not approve', async () => {
    serve(preview());
    renderStatus(grant(), true);

    fireEvent.click(screen.getByRole('button', { name: 'Review delegation' }));

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument();
  });

  it('says so when the review cannot be loaded', async () => {
    server.use(http.get('*/elitea_core/delegation_preview/prompt_lib/:projectId/:applicationId', () => HttpResponse.json({ error: 'boom' }, { status: 500 })));
    renderStatus(grant());

    fireEvent.click(screen.getByRole('button', { name: 'Review delegation' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('The delegation could not be loaded.');
  });
});
