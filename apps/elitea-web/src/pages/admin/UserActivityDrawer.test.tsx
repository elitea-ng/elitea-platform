/**
 * Rendering + query guard for `pages/admin/UserActivityDrawer.tsx`.
 *
 * The properties worth asserting are the ones a "does it render?" test passes
 * straight through:
 *
 *  1. Every query is SCOPED to the user the drawer was opened for. This drawer
 *     reuses the deployment-wide audit endpoints; a missing `user_id` would
 *     show the whole platform's traces under one person's name, and the rows
 *     would look perfectly plausible.
 *  2. It queries nothing at all while closed — the control sits on every row of
 *     a 20-row table, so an ungated drawer is 20 audit sweeps per page render.
 *  3. Opening it for a SECOND user does not inherit the first's state.
 *  4. A failed listing is reported, not rendered as a quiet user.
 *  5. The activity summary strip (ADR-0058 E10.4b) shows a person's model
 *     calls even when they have no audit rows, and links to Analytics › Users.
 *
 * Every handler is a generated MSW handler answering its operation's
 * `v2.yaml` example (ADR-0058 E10.5b): no row is written inline here.
 */
import { useState } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import {
  getGetAuditSpanHeatmapMockHandler,
  getGetAuditSpanHeatmapResponseMock,
  getGetAuditTraceHeatmapMockHandler,
  getGetAuditTraceHeatmapResponseMock,
  getGetUserActivitySummaryMockHandler,
  getGetUserActivitySummaryResponseMock,
  getListAuditSpansMockHandler,
  getListAuditSpansResponseMock,
  getListAuditTracesMockHandler,
  getListAuditTracesResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { UserActivityDrawer } from './UserActivityDrawer';
import type { AdminUserRow } from './api/adminUsersApi';
import { renderAdminRoute } from './__tests__/testRouter';

function person(id: string, name: string): AdminUserRow {
  return {
    id,
    name,
    email: `${name.toLowerCase()}@example.com`,
    last_login: '2026-08-01T10:00:00',
    suspended: false,
    is_admin: false,
    admin_roles: [],
  };
}

let requestedUrls: string[] = [];

function useDrawerHandlers(): void {
  server.use(
    getListAuditTracesMockHandler(({ request }) => {
      requestedUrls.push(request.url);
      return getListAuditTracesResponseMock();
    }),
    getListAuditSpansMockHandler(({ request }) => {
      requestedUrls.push(request.url);
      return getListAuditSpansResponseMock();
    }),
    getGetAuditTraceHeatmapMockHandler(({ request }) => {
      requestedUrls.push(request.url);
      return getGetAuditTraceHeatmapResponseMock();
    }),
    getGetAuditSpanHeatmapMockHandler(({ request }) => {
      requestedUrls.push(request.url);
      return getGetAuditSpanHeatmapResponseMock();
    }),
    getGetUserActivitySummaryMockHandler(({ request }) => {
      requestedUrls.push(request.url);
      return getGetUserActivitySummaryResponseMock();
    }),
  );
}

function auditUrls(): string[] {
  return requestedUrls.filter((url) => url.includes('/elitea_core/'));
}

beforeEach(() => {
  requestedUrls = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  useDrawerHandlers();
});

afterEach(() => {
  resetGeneratedClient();
});

describe('Admin › Users › activity drawer', () => {
  it('names the user it was opened for', async () => {
    renderAdminRoute(<UserActivityDrawer user={person('00000011-0000-4000-8001-000000000000', 'Ada')} onClose={() => {}} />);

    expect(await screen.findByText('Ada (ID: 00000011…)')).toBeInTheDocument();
  });

  it('is a dialog named by its heading, and Close and Escape close it', async () => {
    const onClose = vi.fn();
    const user = userEvent.setup();
    renderAdminRoute(<UserActivityDrawer user={person('00000011-0000-4000-8001-000000000000', 'Ada')} onClose={onClose} />);

    const dialog = await screen.findByRole('dialog', { name: 'User activity' });
    expect(within(dialog).getByRole('heading', { level: 2, name: 'User activity' })).toBeInTheDocument();

    await user.click(within(dialog).getByRole('button', { name: 'Close' }));
    expect(onClose).toHaveBeenCalledTimes(1);
    await user.keyboard('{Escape}');
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it('Refresh in the header reads the listing and the heatmap again', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<UserActivityDrawer user={person('00000011-0000-4000-8001-000000000000', 'Ada')} onClose={() => {}} />);
    await screen.findByText(getListAuditTracesResponseMock().rows[0]!.user_email!);
    const before = auditUrls().length;

    await user.click(screen.getByRole('button', { name: 'Refresh' }));

    await waitFor(() => expect(auditUrls().length).toBeGreaterThanOrEqual(before + 2));
    const again = auditUrls().slice(before);
    expect(again.some((url) => url.includes('/audit_traces/'))).toBe(true);
    expect(again.some((url) => url.includes('/audit_trace_heatmap/'))).toBe(true);
  });

  it('falls back to the email for a user with no name', async () => {
    // System accounts carry an email and an empty name. The reference rendered
    // them as "  (ID: 7)".
    renderAdminRoute(
      <UserActivityDrawer user={{ ...person('00000007-0000-4000-8001-000000000000', 'Svc'), name: '' }} onClose={() => {}} />,
    );

    expect(await screen.findByText('svc@example.com (ID: 00000007…)')).toBeInTheDocument();
  });

  it('states what it covers, links to the docs, and names the searched fields', async () => {
    // ADR-0058 E10.4a: the audit trail holds administrative and security
    // actions, not chats or model calls, so an ordinary user's drawer is
    // usually empty. It must say so rather than look like "did nothing".
    renderAdminRoute(<UserActivityDrawer user={person('00000011-0000-4000-8001-000000000000', 'Ada')} onClose={() => {}} />);

    const scope = await screen.findByTestId('user-activity-scope');
    expect(scope).toHaveTextContent('Administrative and security-relevant actions by this user.');
    const link = screen.getByRole('link', { name: 'What this covers' });
    expect(link.getAttribute('href')).toMatch(/\/admin\/users-and-roles#user-activity$/);

    // Exactly the fields the server's `search` matches (searchCondition in
    // services/elitea-main/internal/api/v2/eliteacore/audit_query.go): no
    // tools, no projects.
    expect(screen.getByPlaceholderText('Search action, entity, route, email')).toBeInTheDocument();
  });

  it('scopes EVERY audit query to that user', async () => {
    renderAdminRoute(<UserActivityDrawer user={person('00000011-0000-4000-8001-000000000000', 'Ada')} onClose={() => {}} />);
    await screen.findByText('Ada (ID: 00000011…)');

    // Both the listing and the heatmap must carry it: a heatmap filtered
    // differently from the table below it is a lie about the same data.
    await waitFor(() => expect(auditUrls().length).toBeGreaterThanOrEqual(2));
    for (const url of auditUrls()) {
      expect(url).toContain('user_id=00000011-0000-4000-8001-000000000000');
    }
  });

  it('renders trace rows from the shared audit endpoint', async () => {
    renderAdminRoute(<UserActivityDrawer user={person('00000011-0000-4000-8001-000000000000', 'Ada')} onClose={() => {}} />);

    expect(await screen.findByText(getListAuditTracesResponseMock().rows[0]!.user_email!)).toBeInTheDocument();
  });

  it('switches to spans and re-queries the span endpoint, still scoped', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<UserActivityDrawer user={person('00000011-0000-4000-8001-000000000000', 'Ada')} onClose={() => {}} />);
    await screen.findByText('Ada (ID: 00000011…)');

    await user.click(screen.getByRole('tab', { name: 'Spans' }));

    await waitFor(() =>
      expect(
        auditUrls().some(
          (url) => url.includes('/elitea_core/audit/administration') && url.includes('user_id=00000011-0000-4000-8001-000000000000'),
        ),
      ).toBe(true),
    );
  });

  it('does not query at all while it is closed', async () => {
    renderAdminRoute(<UserActivityDrawer user={null} onClose={() => {}} />);

    // The activity control sits on every row of the users table, so a drawer
    // that queried while closed would be one audit sweep per row.
    await waitFor(() => expect(auditUrls()).toHaveLength(0));
    expect(screen.queryByRole('tab', { name: 'Traces' })).not.toBeInTheDocument();
  });

  it('rebuilds its state for a second user rather than inheriting the first', async () => {
    // Switched from INSIDE the tree: `rerender` would replace the providers
    // `renderAdminRoute` mounted, which is not what the page does — it swaps
    // the `user` prop while everything above stays put.
    function SwitchableDrawer() {
      const [current, setCurrent] = useState(person('00000011-0000-4000-8001-000000000000', 'Ada'));
      return (
        <>
          <button type="button" onClick={() => setCurrent(person('00000012-0000-4000-8001-000000000000', 'Bo'))}>
            switch
          </button>
          <UserActivityDrawer user={current} onClose={() => {}} />
        </>
      );
    }

    const user = userEvent.setup();
    renderAdminRoute(<SwitchableDrawer />);
    await screen.findByText('Ada (ID: 00000011…)');

    // Leave the first user on the Spans view.
    await user.click(screen.getByRole('tab', { name: 'Spans' }));
    await waitFor(() =>
      expect(screen.getByRole('tab', { name: 'Spans' })).toHaveAttribute('aria-selected', 'true'),
    );

    // `hidden: true`: MUI's modal Drawer marks its siblings `aria-hidden`, so
    // the switch control is outside the accessibility tree while it is open.
    await user.click(screen.getByRole('button', { name: 'switch', hidden: true }));

    expect(await screen.findByText('Bo (ID: 00000012…)')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Traces' })).toHaveAttribute('aria-selected', 'true');
    await waitFor(() =>
      expect(auditUrls().some((url) => url.includes('user_id=00000012-0000-4000-8001-000000000000'))).toBe(true),
    );
  });

  it('reports a failed listing instead of rendering it as a quiet user', async () => {
    server.use(
      http.get('*/elitea_core/audit_traces/administration', () =>
        HttpResponse.json({ error: 'failed to query audit traces' }, { status: 500 }),
      ),
    );
    renderAdminRoute(<UserActivityDrawer user={person('00000011-0000-4000-8001-000000000000', 'Ada')} onClose={() => {}} />);

    expect(await screen.findByText('Failed to load this user’s activity.')).toBeInTheDocument();
  });

  it('shows model calls in the summary strip for a user with no audit rows, linked to Analytics', async () => {
    // ADR-0058 E10.4b: chats and model calls are not audit rows, so an
    // ordinary user's table is empty. The strip still shows what they used.
    server.use(getListAuditTracesMockHandler({ rows: [], total: 0 }));
    renderAdminRoute(<UserActivityDrawer user={person('00000011-0000-4000-8001-000000000000', 'Ada')} onClose={() => {}} />);

    const strip = await screen.findByTestId('user-activity-summary');
    const [firstDay] = getGetUserActivitySummaryResponseMock().days;
    // One link per day, named with its date, opening Analytics › Users on
    // this person over that UTC day.
    const link = await within(strip).findByRole('link', {
      name: `${firstDay!.date}: ${firstDay!.model_calls} model calls, ${firstDay!.runs_with_model_calls} runs that called a model`,
    });
    expect(link).toHaveTextContent(`Model calls: ${firstDay!.model_calls}`);
    expect(link).toHaveTextContent(`Runs that called a model: ${firstDay!.runs_with_model_calls}`);
    const href = new URL(link.getAttribute('href')!, 'https://elitea.example');
    expect(href.pathname).toBe('/app/settings/analytics');
    expect(href.searchParams.get('user_id')).toBe('00000011-0000-4000-8001-000000000000');
    expect(href.searchParams.get('date_from')).toBe(`${firstDay!.date}T00:00:00.000Z`);
    expect(href.searchParams.get('date_to')).toBe(`${firstDay!.date}T23:59:59.999Z`);
    expect(within(strip).getAllByTestId('user-activity-summary-day')).toHaveLength(
      getGetUserActivitySummaryResponseMock().days.length,
    );
    expect(await screen.findByText('No traces found')).toBeInTheDocument();

    // The summary is asked for this user over the drawer's own window.
    const summaryUrl = requestedUrls.find((url) => url.includes('/user_activity_summary/'));
    const query = new URL(summaryUrl!).searchParams;
    expect(query.get('user_id')).toBe('00000011-0000-4000-8001-000000000000');
    // Widened to whole UTC days, the unit the counts are in.
    expect(query.get('date_from')).toMatch(/T00:00:00\.000Z$/);
    expect(query.get('date_to')).toMatch(/T00:00:00\.000Z$/);
  });

  it('says so when the user made no model calls, and reports a failed summary', async () => {
    server.use(getGetUserActivitySummaryMockHandler({ days: [] }));
    const first = renderAdminRoute(<UserActivityDrawer user={person('00000011-0000-4000-8001-000000000000', 'Ada')} onClose={() => {}} />);
    expect(await screen.findByText('No model calls in this range.')).toBeInTheDocument();
    first.unmount();

    server.use(
      http.get('*/elitea_core/user_activity_summary/administration', () =>
        HttpResponse.json({ error: 'failed to query user activity summary' }, { status: 500 }),
      ),
    );
    const second = renderAdminRoute(<UserActivityDrawer user={person('00000012-0000-4000-8001-000000000000', 'Bo')} onClose={() => {}} />);
    expect(await screen.findByText('Failed to load the activity summary.')).toBeInTheDocument();
    second.unmount();

    // A deleted account is named as such, not as a load failure.
    server.use(
      http.get('*/elitea_core/user_activity_summary/administration', () =>
        HttpResponse.json({ code: 'audit.activity_user_not_found' }, { status: 404 }),
      ),
    );
    const third = renderAdminRoute(<UserActivityDrawer user={person('00000013-0000-4000-8001-000000000000', 'Cy')} onClose={() => {}} />);
    expect(await screen.findByText('This account no longer exists. Reload the Users page.')).toBeInTheDocument();
    third.unmount();

    // A deployment without the request log says the summary is unavailable.
    server.use(
      http.get('*/elitea_core/user_activity_summary/administration', () =>
        HttpResponse.json({ code: 'audit.activity_source_absent' }, { status: 501 }),
      ),
    );
    renderAdminRoute(<UserActivityDrawer user={person('00000014-0000-4000-8001-000000000000', 'Di')} onClose={() => {}} />);
    expect(
      await screen.findByText('The activity summary is not available on this deployment: it has no gateway request log.'),
    ).toBeInTheDocument();
  });
});
