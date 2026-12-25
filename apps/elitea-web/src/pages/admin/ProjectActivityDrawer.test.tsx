/**
 * Rendering + query guard for `pages/admin/ProjectActivityDrawer.tsx` (unit A14).
 *
 * The three properties worth asserting here are all ones a "does it render?"
 * test passes straight through:
 *
 *  1. Every query is SCOPED to the project the drawer was opened for. This
 *     drawer reuses the deployment-wide audit endpoints; a missing `project_id`
 *     would show another tenant's traces under this project's name, and the
 *     rows would look perfectly plausible.
 *  2. The per-member squares reflect the `project_user_activity` response.
 *     That endpoint was an empty-array stub with no route before this unit, so
 *     "the squares render" is exactly what the broken version also did — the
 *     assertion has to be on the counts.
 *  3. Opening the drawer for a SECOND project does not inherit the first's
 *     state. The reference resets some fields on close and leaks the rest.
 *
 * The audit and activity data is the contract's (issue 3645): every audit
 * handler and body is the generated MSW mock of its operation, built from the
 * `v2.yaml` examples. auditContractMocks.test.ts fails this file if it writes
 * an audit row inline. Only the member list, which no audit read answers, is a
 * typed constant here.
 */
import { useState } from 'react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';

import {
  getGetAuditSpanHeatmapMockHandler,
  getGetAuditSpanHeatmapResponseMock,
  getGetAuditTraceHeatmapMockHandler,
  getGetAuditTraceHeatmapResponseMock,
  getListAuditSpansMockHandler,
  getListAuditSpansResponseMock,
  getListAuditTracesMockHandler,
  getListAuditTracesResponseMock,
  getListProjectUserActivityMockHandler,
  getListProjectUserActivityResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { ProjectActivityDrawer } from './ProjectActivityDrawer';
import type { AdminProjectRow } from './api/adminProjectsApi';
import { renderAdminRoute } from './__tests__/testRouter';

function project(id: string, name: string): AdminProjectRow {
  return {
    id: `${String(id).padStart(8, '0')}-0000-4000-8001-000000000000`,
    name,
    owner_id: '00000001-0000-4000-8001-000000000000',
    owner_name: 'Ada Owner',
    admin_names: [],
    status: 'active',
    suspended: false,
    create_success: true,
    is_personal: false,
  };
}

/** The contract example of the activity read: its busiest person. */
const BUSIEST = getListProjectUserActivityResponseMock().rows[0]!;

interface MemberRow {
  readonly id: string;
  readonly email: string;
  readonly name: string;
  readonly roles: readonly string[];
}

/**
 * The project's members: the busiest person of the activity example, and one
 * member the example has no row for. Not an audit read, so not a contract mock.
 */
const MEMBERS: { readonly rows: readonly MemberRow[]; readonly total: number } = {
  rows: [
    { id: String(BUSIEST.user_id), email: 'busy@example.com', name: 'Busy Person', roles: ['admin'] },
    { id: '9078', email: 'idle@example.com', name: 'Idle Person', roles: ['viewer'] },
  ],
  total: 2,
};

/** The server's answer to a read that failed (ErrorResponse). */
const FAILED_READ: { readonly error: string } = { error: 'failed to read the audit trail' };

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
    getListProjectUserActivityMockHandler(({ request }) => {
      requestedUrls.push(request.url);
      return getListProjectUserActivityResponseMock();
    }),
    http.get('*/admin/users/administration/*', ({ request }) => {
      requestedUrls.push(request.url);
      return HttpResponse.json(MEMBERS);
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

describe('Admin › Projects › activity drawer', () => {
  it('names the project it was opened for', async () => {
    renderAdminRoute(<ProjectActivityDrawer project={project('00000041-0000-4000-8001-000000000000', 'atlas')} onClose={() => {}} />);

    expect(await screen.findByText('atlas (ID: 00000041-0000-4000-8001-000000000000)')).toBeInTheDocument();
  });

  it('scopes EVERY audit query to that project', async () => {
    renderAdminRoute(<ProjectActivityDrawer project={project('00000041-0000-4000-8001-000000000000', 'atlas')} onClose={() => {}} />);
    await screen.findByText('atlas (ID: 00000041-0000-4000-8001-000000000000)');

    // Both the listing and the heatmap must carry it: a heatmap filtered
    // differently from the table below it is a lie about the same data.
    await waitFor(() => expect(auditUrls().length).toBeGreaterThanOrEqual(3));
    for (const url of auditUrls()) {
      expect(url).toContain('project_id=00000041-0000-4000-8001-000000000000');
    }
  });

  it('renders trace rows from the shared audit endpoint', async () => {
    renderAdminRoute(<ProjectActivityDrawer project={project('00000041-0000-4000-8001-000000000000', 'atlas')} onClose={() => {}} />);

    // The root action of the example's legal hold trace.
    expect(await screen.findByText('legal_hold.create')).toBeInTheDocument();
  });

  it('shades the per-member squares from the activity counts', async () => {
    renderAdminRoute(<ProjectActivityDrawer project={project('00000041-0000-4000-8001-000000000000', 'atlas')} onClose={() => {}} />);

    const strip = await screen.findByTestId('project-user-activity');
    // One square per MEMBER, labelled with that member's count — so the strip
    // distinguishes the busy member from the idle one. The stub this endpoint
    // used to be returned an empty array, which renders both as 0.
    expect(within(strip).getByLabelText(`Busy Person: ${BUSIEST.event_count}`)).toBeInTheDocument();
    expect(within(strip).getByLabelText('Idle Person: 0')).toBeInTheDocument();
    expect(screen.getByText(/1 \/ 2 active/)).toBeInTheDocument();
  });

  it('switches to spans and re-queries the span endpoint, still scoped', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<ProjectActivityDrawer project={project('00000041-0000-4000-8001-000000000000', 'atlas')} onClose={() => {}} />);
    await screen.findByText('atlas (ID: 00000041-0000-4000-8001-000000000000)');

    await user.click(screen.getByRole('tab', { name: 'Spans' }));

    await waitFor(() =>
      expect(
        auditUrls().some(
          (url) => url.includes('/elitea_core/audit/administration') && url.includes('project_id=00000041-0000-4000-8001-000000000000'),
        ),
      ).toBe(true),
    );
  });

  it('does not query at all while it is closed', async () => {
    renderAdminRoute(<ProjectActivityDrawer project={null} onClose={() => {}} />);

    // A drawer that queries for `project_id=` with no id on every page render is the
    // reference's `skip: !open || !projectId` guard, restated.
    await waitFor(() => expect(auditUrls()).toHaveLength(0));
    expect(screen.queryByRole('tab', { name: 'Traces' })).not.toBeInTheDocument();
  });

  it('rebuilds its state for a second project rather than inheriting the first', async () => {
    // Switched from INSIDE the tree: `rerender` would replace the providers
    // `renderAdminRoute` mounted, which is not what the page does — it swaps
    // the `project` prop while everything above stays put.
    function SwitchableDrawer() {
      const [current, setCurrent] = useState(project('00000041-0000-4000-8001-000000000000', 'atlas'));
      return (
        <>
          <button type="button" onClick={() => setCurrent(project('00000042-0000-4000-8001-000000000000', 'borealis'))}>
            switch
          </button>
          <ProjectActivityDrawer project={current} onClose={() => {}} />
        </>
      );
    }

    const user = userEvent.setup();
    renderAdminRoute(<SwitchableDrawer />);
    await screen.findByText('atlas (ID: 00000041-0000-4000-8001-000000000000)');

    // Leave the first project on the Spans view.
    await user.click(screen.getByRole('tab', { name: 'Spans' }));
    await waitFor(() =>
      expect(screen.getByRole('tab', { name: 'Spans' })).toHaveAttribute('aria-selected', 'true'),
    );

    // `hidden: true`: MUI's modal Drawer marks its siblings `aria-hidden`, so
    // the switch control is outside the accessibility tree while it is open.
    await user.click(screen.getByRole('button', { name: 'switch', hidden: true }));

    expect(await screen.findByText('borealis (ID: 00000042-0000-4000-8001-000000000000)')).toBeInTheDocument();
    // The reference leaks the view mode, page size and sort between projects.
    expect(screen.getByRole('tab', { name: 'Traces' })).toHaveAttribute('aria-selected', 'true');
  });

  it('reports a failed listing instead of rendering it as a quiet project', async () => {
    server.use(
      http.get('*/elitea_core/audit_traces/administration', () =>
        HttpResponse.json(FAILED_READ, { status: 500 }),
      ),
    );
    renderAdminRoute(<ProjectActivityDrawer project={project('00000041-0000-4000-8001-000000000000', 'atlas')} onClose={() => {}} />);

    expect(
      await screen.findByText('Failed to load this project’s activity.'),
    ).toBeInTheDocument();
  });

  it('reports a failed per-user activity read rather than greying every square', async () => {
    server.use(
      http.get('*/elitea_core/project_user_activity/administration', () =>
        HttpResponse.json(FAILED_READ, { status: 500 }),
      ),
    );
    renderAdminRoute(<ProjectActivityDrawer project={project('00000041-0000-4000-8001-000000000000', 'atlas')} onClose={() => {}} />);

    // The reference has no error branch here at all, so a 500 renders as
    // "No users found" — a fact about the project rather than about the request.
    expect(await screen.findByText('Failed to load per-user activity.')).toBeInTheDocument();
  });
});
