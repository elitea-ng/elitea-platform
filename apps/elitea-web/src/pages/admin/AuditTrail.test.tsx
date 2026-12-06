/**
 * Rendering + query-path guard for `pages/admin/AuditTrail.tsx` (unit A14).
 *
 * `pages/settings/Users.tsx` had NO rendering test before #130, which is how a
 * totally-empty members table shipped. This page is a pure READ surface, so the
 * "write reaches the server" assertions its Users twin makes have no analogue —
 * the equivalent risk here is a page that renders beautifully off the WRONG
 * query, or off no query at all. Two of its four endpoints were empty stubs
 * until this unit, and one of them answered with an `items` key the client has
 * never read, so "something rendered" is not evidence of anything.
 *
 * Accordingly every case below asserts BOTH halves: what the server was asked,
 * and what came back onto the screen.
 *
 * The data is the contract's (ADR-0058 E10.5b): every handler is a generated
 * MSW handler and every body is the `v2.yaml` example of its operation, which
 * is product-shaped (a `session` row with no HTTP fields, a `legal_hold` row,
 * a row written with no trace id, a deleted account). No row is written
 * inline here; auditContractMocks.test.ts fails the file if one is.
 */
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
} from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AUDIT_EVENT_TYPES, eventTypesOfTab } from './api/adminAuditApi';
import auditPalette from './auditPalette.json';
import { AdminAuditTrail } from './AuditTrail';
import { renderAdminRoute } from './__tests__/testRouter';

interface RecordedRequest {
  readonly path: string;
  readonly url: URL;
}

let recorded: RecordedRequest[] = [];

function record(request: Request, path: string): void {
  recorded.push({ path, url: new URL(request.url) });
}

function requestsTo(path: string): RecordedRequest[] {
  return recorded.filter((entry) => entry.path === path);
}

function lastRequestTo(path: string): RecordedRequest | undefined {
  return requestsTo(path).at(-1);
}

/** The contract examples, as the operations answer them. */
const SPANS = getListAuditSpansResponseMock();
const TRACES = getListAuditTracesResponseMock();
const TRACE_HEATMAP = getGetAuditTraceHeatmapResponseMock();

/** The trace heatmap example's 100ms-1s cell: the one populated cell of its bucket. */
const DRILL_BAND = '100ms-1s';
const DRILL_BUCKET = TRACE_HEATMAP.data
  .find((series) => series.id === DRILL_BAND)!
  .data.find((point) => point.y !== null)!.x;
const BUCKET_SECONDS = TRACE_HEATMAP.metadata.interval_seconds;

function useAuditHandlers(): void {
  server.use(
    getListAuditSpansMockHandler(({ request }) => {
      record(request, 'audit');
      return getListAuditSpansResponseMock();
    }),
    getListAuditTracesMockHandler(({ request }) => {
      record(request, 'audit_traces');
      return getListAuditTracesResponseMock();
    }),
    getGetAuditSpanHeatmapMockHandler(({ request }) => {
      record(request, 'audit_heatmap');
      return getGetAuditSpanHeatmapResponseMock();
    }),
    getGetAuditTraceHeatmapMockHandler(({ request }) => {
      record(request, 'audit_trace_heatmap');
      return getGetAuditTraceHeatmapResponseMock();
    }),
  );
}

async function switchToSpans(user: ReturnType<typeof userEvent.setup>): Promise<void> {
  await user.click(screen.getByRole('tab', { name: 'Spans' }));
  await screen.findAllByTestId('audit-span-row');
}

beforeEach(() => {
  recorded = [];
  configureGeneratedClient({ baseUrl: '/api/v2' });
  useAuditHandlers();
});

afterEach(() => {
  resetGeneratedClient();
});

describe('Admin › Audit Trail', () => {
  it('renders one row per trace from the {rows,total} body, with the aggregate the server computed', async () => {
    renderAdminRoute(<AdminAuditTrail />);

    expect(await screen.findByText('legal_hold.create')).toBeInTheDocument();
    expect(screen.getAllByTestId('audit-trace-row')).toHaveLength(TRACES.rows.length);
    expect(screen.queryByText('No traces found')).not.toBeInTheDocument();

    // Product-shaped rows are all visible in the default view: a browser
    // session row (no HTTP fields), legal holds, and the row written with no
    // trace id (session.logout), which the server groups as its own trace.
    expect(screen.getByText('session.start')).toBeInTheDocument();
    expect(screen.getByText('session.logout')).toBeInTheDocument();
    expect(screen.getByText('legal_hold.release')).toBeInTheDocument();

    const table = screen.getByRole('table', { name: 'Audit traces' });
    expect(within(table).getByText('ana.lopez@example.com')).toBeInTheDocument();

    // The trace's own wall-clock duration, formatted, not the raw number.
    expect(within(table).getByText('18ms')).toBeInTheDocument();
    expect(within(table).getByText('<1ms')).toBeInTheDocument();

    // span_count comes from the server's aggregate. Deriving it from the
    // (lazy, unexpanded) span panel would report 0 for every row.
    const firstRow = screen.getAllByTestId('audit-trace-row')[0]!;
    expect(within(firstRow).getByText(String(TRACES.rows[0]!.span_count))).toBeInTheDocument();

    expect(screen.getByText(`1–${TRACES.total} / ${TRACES.total}`)).toBeInTheDocument();
  });

  it('asks the TRACE endpoints in the traces view, and the SPAN endpoints in the spans view', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');

    // Traces view: the grouped listing and the trace heatmap. The span
    // endpoints must not be touched — they count different things, and one
    // trace of five spans is one row here and five there.
    expect(requestsTo('audit_traces')).not.toHaveLength(0);
    expect(requestsTo('audit_trace_heatmap')).not.toHaveLength(0);
    expect(requestsTo('audit')).toHaveLength(0);
    expect(requestsTo('audit_heatmap')).toHaveLength(0);

    await switchToSpans(user);

    expect(requestsTo('audit')).not.toHaveLength(0);
    expect(requestsTo('audit_heatmap')).not.toHaveLength(0);
  });

  it('renders spans with their real columns, and links only the ones that have a trace', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');
    await switchToSpans(user);

    expect(screen.getAllByTestId('audit-span-row')).toHaveLength(SPANS.rows.length);

    const table = screen.getByRole('table', { name: 'Audit events' });
    // status_code is read from the row. The admin Users reference page rendered
    // a chip off a column that does not exist, so it showed one constant for
    // every row; both distinct codes here have to appear.
    expect(within(table).getByText('201')).toBeInTheDocument();
    expect(within(table).getByText('404')).toBeInTheDocument();
    expect(within(table).getByText('18ms')).toBeInTheDocument();
    expect(within(table).getByText('4ms')).toBeInTheDocument();

    // A span with a trace drills down; the one written with no trace id
    // (session.logout) is plain text, not a link that would go nowhere.
    expect(screen.getByRole('button', { name: 'legal_hold.create' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'session.logout' })).not.toBeInTheDocument();
    expect(within(table).getByText('session.logout')).toBeInTheDocument();
  });

  it('renders a span whose account no longer exists as a deleted user with the id', async () => {
    // ADR-0058 E11.1a: the server resolves the email from the account when it
    // reads the row, so a user id with no email is a deleted account. It must
    // not render as the blank of a row that names nobody. The contract example
    // carries one such row (user 31); a row that names nobody is the first
    // example row with its user removed.
    server.use(
      getListAuditSpansMockHandler(({ request }) => {
        record(request, 'audit');
        const [first, ...rest] = getListAuditSpansResponseMock().rows;
        return { total: SPANS.total, rows: [{ ...first!, user_id: null, user_email: null }, ...rest] };
      }),
    );
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');
    await switchToSpans(user);

    const table = screen.getByRole('table', { name: 'Audit events' });
    expect(within(table).getByText('Deleted user (ID: 31)')).toBeInTheDocument();
    // A span with no user id at all is a dash, not a deleted user and not the
    // email the example row carried.
    const rows = screen.getAllByTestId('audit-span-row');
    expect(within(rows[0]!).queryByText(/Deleted user/)).not.toBeInTheDocument();
    expect(within(rows[0]!).queryByText(SPANS.rows[0]!.user_email!)).not.toBeInTheDocument();
    expect(within(rows[0]!).getAllByText('—').length).toBeGreaterThan(0);
  });

  it('renders a trace whose account no longer exists as a deleted user with the id', async () => {
    renderAdminRoute(<AdminAuditTrail />);

    expect(await screen.findByText('Deleted user (ID: 31)')).toBeInTheDocument();
  });

  it('expands a trace by fetching only that trace’s spans', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');

    // Nothing is fetched for a collapsed trace: the panel is lazy, and eagerly
    // loading every trace's spans is a second query per row.
    expect(requestsTo('audit')).toHaveLength(0);

    await user.click(screen.getAllByRole('button', { name: 'Expand trace' })[0]!);

    await waitFor(() =>
      expect(screen.getAllByTestId('audit-trace-span-row')).toHaveLength(SPANS.rows.length),
    );
    const spanRequest = lastRequestTo('audit');
    expect(spanRequest?.url.searchParams.get('trace_id')).toBe(TRACES.rows[0]!.trace_id);
    // Ascending, so the spans read in the order they happened rather than in
    // the listing's newest-first order.
    expect(spanRequest?.url.searchParams.get('sort_order')).toBe('asc');
  });

  it('drills the tables into the exact bucket and duration band of a clicked heatmap cell', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');

    // Only populated cells are buttons: an empty cell has nothing to drill
    // into, and a chart of no-op buttons is the "dead control" defect at scale.
    const populated = TRACE_HEATMAP.data.flatMap((series) => series.data).filter((point) => point.y !== null);
    const cells = within(screen.getByTestId('audit-heatmap')).getAllByRole('button');
    expect(cells).toHaveLength(populated.length);
    const cell = cells.find((candidate) => candidate.getAttribute('aria-label')?.includes(`· ${DRILL_BAND} ·`));
    expect(cell).toHaveAccessibleName(expect.stringContaining('1 traces'));

    await user.click(cell!);

    await waitFor(() => {
      const query = lastRequestTo('audit_traces')?.url.searchParams;
      // The band's millisecond bounds, from DURATION_BANDS.
      expect(query?.get('duration_min')).toBe('100');
      expect(query?.get('duration_max')).toBe('1000');
      // The bucket's own window: its start, and its start + interval_seconds
      // taken from the server's metadata rather than guessed.
      expect(query?.get('date_from')).toBe(new Date(DRILL_BUCKET * 1000).toISOString());
      expect(query?.get('date_to')).toBe(new Date((DRILL_BUCKET + BUCKET_SECONDS) * 1000).toISOString());
    });

    // And the drill-down is visible and removable, rather than silently
    // shrinking the table. The chip names the band it filtered to.
    const chip = await screen.findByText((content) => content.endsWith(`· ${DRILL_BAND}`));
    expect(chip).toBeInTheDocument();
    // …and it carries a delete affordance, so the drill-down can be undone
    // without reloading the page.
    expect(within(chip.parentElement!).getByTestId('CancelIcon')).toBeInTheDocument();
  });

  it('asks the server for the search term rather than filtering the loaded page', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');

    await user.type(screen.getByPlaceholderText('Search action, entity, route, email'), 'legal_hold');

    // The listing is paginated server-side over millions of rows, so a
    // client-side filter would only ever search the 50 already loaded.
    await waitFor(
      () => expect(lastRequestTo('audit_traces')?.url.searchParams.get('search')).toBe('legal_hold'),
      { timeout: 3000 },
    );
    // The chart has to move with it, or it describes a different query than the
    // table underneath it.
    await waitFor(() =>
      expect(lastRequestTo('audit_trace_heatmap')?.url.searchParams.get('search')).toBe('legal_hold'),
    );
  });

  it('asks the server for the tab, never a hand-kept type list', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');

    // The server resolves the tab: the user tab is every type that is not a
    // system type, so a legacy or new type is never filtered out here.
    const first = lastRequestTo('audit_traces')?.url.searchParams;
    expect(first?.get('tab')).toBe('user');
    expect(first?.get('event_type')).toBeNull();

    await user.click(screen.getByRole('tab', { name: 'System' }));

    await waitFor(() => expect(lastRequestTo('audit_traces')?.url.searchParams.get('tab')).toBe('system'));
    expect(lastRequestTo('audit_traces')?.url.searchParams.get('event_type')).toBeNull();
  });

  it('covers the server vocabulary with the two tabs, and has a colour for every type', () => {
    // auditEventTypes.json is the server's audit.EventTypes (a Go test keeps
    // them equal); legal_hold, retention, chat and session must be on a tab.
    const vocabulary = AUDIT_EVENT_TYPES.map((entry) => entry.event_type);
    const covered = [...eventTypesOfTab('user'), ...eventTypesOfTab('system')];
    expect([...covered].sort()).toEqual([...vocabulary].sort());
    for (const eventType of ['legal_hold', 'retention', 'chat', 'session', 'admin_task']) {
      expect(vocabulary).toContain(eventType);
    }
    const colors: Record<string, string> = auditPalette.eventTypeColors;
    for (const eventType of vocabulary) {
      expect(colors[eventType], `no palette colour for ${eventType}`).toMatch(/^#[0-9A-F]{6}$/i);
    }
    // No dead type is offered.
    for (const dead of ['socketio', 'rpc', 'llm']) {
      expect(covered).not.toContain(dead);
    }
  });

  it('sorts on the server, and resets the sort column when the view changes', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');

    expect(lastRequestTo('audit_traces')?.url.searchParams.get('sort_by')).toBe('start_time');

    await user.click(screen.getByRole('button', { name: 'Duration' }));
    await waitFor(() => {
      const query = lastRequestTo('audit_traces')?.url.searchParams;
      expect(query?.get('sort_by')).toBe('duration_ms');
      expect(query?.get('sort_order')).toBe('desc');
    });

    // Same column again flips the direction rather than re-sending `desc`.
    await user.click(screen.getByRole('button', { name: 'Duration' }));
    await waitFor(() =>
      expect(lastRequestTo('audit_traces')?.url.searchParams.get('sort_order')).toBe('asc'),
    );

    // `start_time` is not a column the SPAN endpoint's allow-list accepts, so
    // carrying it across would silently fall back on the server.
    await switchToSpans(user);
    await waitFor(() => expect(lastRequestTo('audit')?.url.searchParams.get('sort_by')).toBe('timestamp'));
  });

  it('applies a draft filter only when Apply is pressed', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');

    await user.type(screen.getByLabelText('Project'), '42');

    // Typing alone must not re-query: this is the largest table in the product
    // and one scan per keystroke is the reason the reference page has an Apply
    // button at all.
    await new Promise((resolve) => setTimeout(resolve, 100));
    expect(lastRequestTo('audit_traces')?.url.searchParams.get('project_id')).toBeNull();

    await user.click(screen.getByRole('button', { name: 'Apply' }));

    await waitFor(() =>
      expect(lastRequestTo('audit_traces')?.url.searchParams.get('project_id')).toBe('42'),
    );
  });

  it('refetches when Refresh is pressed, rather than re-rendering the cached answer', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');

    const before = requestsTo('audit_traces').length;
    await user.click(screen.getByRole('button', { name: 'Refresh' }));

    // The filters are unchanged, so without a cache-busting key react-query
    // would serve the same answer and the button would do nothing visible.
    await waitFor(() => expect(requestsTo('audit_traces').length).toBeGreaterThan(before));
  });

  it('reports a failed read instead of rendering it as an empty trail', async () => {
    server.use(
      http.get('*/elitea_core/audit_traces/administration', () =>
        HttpResponse.json({ error: 'failed to query audit traces' }, { status: 500 }),
      ),
    );
    renderAdminRoute(<AdminAuditTrail />);

    // "This deployment has no audit history" and "the query blew up" must not
    // render identically — the reassuring one is always the wrong guess.
    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to load the audit trail.');
    expect(screen.queryByText('No traces found')).not.toBeInTheDocument();
  });

  it('renders an empty trail as an empty state, not as an error', async () => {
    server.use(getListAuditTracesMockHandler({ rows: [], total: 0 }));
    renderAdminRoute(<AdminAuditTrail />);

    expect(await screen.findByText('No traces found')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  it('drops the chart caption rather than guessing a bucket width when metadata is unusable', async () => {
    server.use(
      // A zero bucket width is as unusable as a missing one.
      getGetAuditTraceHeatmapMockHandler(() => {
        const body = getGetAuditTraceHeatmapResponseMock();
        return { ...body, metadata: { ...body.metadata, interval_seconds: 0 } };
      }),
    );
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');

    // Without a usable `interval_seconds` a clicked cell cannot be turned into an honest
    // time range, so the chart is withheld instead of offering a drill-down
    // that would land on the wrong window.
    expect(await screen.findByText('No activity to chart for this range.')).toBeInTheDocument();
    expect(screen.queryByTestId('audit-heatmap')).not.toBeInTheDocument();
    // The TABLE is unaffected — one failed read must not blank the page.
    expect(screen.getByText('legal_hold.create')).toBeInTheDocument();
  });

  it('sends both date bounds, which the heatmap endpoints reject a request without', async () => {
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');

    const query = lastRequestTo('audit_trace_heatmap')?.url.searchParams;
    expect(query?.get('date_from')).toBeTruthy();
    expect(query?.get('date_to')).toBeTruthy();
    // The default preset is "Today", so the window is the current local day.
    expect(new Date(query?.get('date_from') ?? '').getTime()).toBeLessThan(
      new Date(query?.get('date_to') ?? '').getTime(),
    );
  });

  it('pages on the server, and offers no next page past the last one', async () => {
    const user = userEvent.setup();
    renderAdminRoute(<AdminAuditTrail />);
    await screen.findByText('legal_hold.create');

    // total 4 with a page size of 50 ⇒ one page.
    expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Previous' })).toBeDisabled();

    await user.click(screen.getByRole('combobox', { name: 'Rows' }));
    await user.click(await screen.findByRole('option', { name: '20' }));

    await waitFor(() => expect(lastRequestTo('audit_traces')?.url.searchParams.get('limit')).toBe('20'));
    expect(lastRequestTo('audit_traces')?.url.searchParams.get('offset')).toBe('0');
  });
});
