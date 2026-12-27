/**
 * Console › Security signals › Signals (ADR-0058 E5.4a, issue 2406) through
 * the REAL admin router: the filters change the request, the list pages by
 * cursor, the actor-role and origin labels, the drawer of a derived signal
 * and its Audit Trail link, and the project mode that never calls a central
 * route. The bodies are the `SecuritySignalSummary` / `SecuritySignalDetail`
 * shapes of `v2.yaml` (the generated mocks are its examples).
 */
import { useState } from 'react';

import { isObjectId } from '@elitea/client-core/ids';
import { cleanup, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import {
  getGetSecuritySignalResponseMock,
  getListSecuritySignalsResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import type { SecuritySignalDetail, SecuritySignalList as SignalPage, SecuritySignalSummary } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { SECURITY_SIGNAL_DETAIL_EXAMPLE, SECURITY_SIGNAL_LIST_EXAMPLE } from '../../../e2e/fixtures/securitySignalListExample';
import { mountAdmin, setUpAccess } from './__tests__/accessHarness';
import { renderAdminRoute } from './__tests__/testRouter';
import { SecuritySignalList } from './SecuritySignalList';

const LIST = '*/console/security_signals';
const [AFFECTED, OTHER] = getListSecuritySignalsResponseMock().signals as [SecuritySignalSummary, SecuritySignalSummary];
// The platform partition has no project: null.
const PLATFORM: SecuritySignalSummary = { ...OTHER, project_id: null };
const DERIVED = getGetSecuritySignalResponseMock();

function summary(id: string, patch: Partial<SecuritySignalSummary>): SecuritySignalSummary {
  return { ...AFFECTED, signal_id: id, ...patch };
}

const ID = {
  jailbreak: '11111111-1111-4111-8111-111111111111',
  desktop: '22222222-2222-4222-8222-222222222222',
  browser: '33333333-3333-4333-8333-333333333333',
  older: '44444444-4444-4444-8444-444444444444',
  witness: '55555555-5555-4555-8555-555555555555',
};

/** Serves the central list from `answer` and records the query of every read. */
function serveList(answer: (query: URLSearchParams) => SignalPage): URLSearchParams[] {
  const queries: URLSearchParams[] = [];
  server.use(
    http.get(LIST, ({ request }) => {
      const query = new URL(request.url).searchParams;
      queries.push(query);
      return HttpResponse.json(answer(query));
    }),
  );
  return queries;
}

function serveDetail(detail: SecuritySignalDetail): void {
  server.use(http.get(`${LIST}/:signalId`, () => HttpResponse.json(detail)));
}

/** The project view's use: the selection in its own state. */
function ProjectHarness() {
  const [selected, setSelected] = useState<string | null>(null);
  return <SecuritySignalList projectId={'00000007-0000-4000-8001-000000000000'} selectedId={selected} onSelect={setSelected} />;
}

function row(id: string): HTMLElement {
  return screen.getByTestId(`security-signal-row-${id}`);
}

async function openSignals(): Promise<void> {
  await mountAdmin('/security/signals/list');
  await screen.findByTestId('security-signals-list', undefined, { timeout: 15_000 });
}

beforeEach(() => {
  setUpAccess();
});

afterEach(() => {
  resetGeneratedClient();
  window.localStorage.clear();
});

describe('the Signals tab', () => {
  it('serves the visual spec the contract examples', () => {
    // The generated mock draws its project ids at random; the rest is the contract example.
    // The project id of each example is checked on its own: null (the platform) or a GUID.
    for (const signal of [...SECURITY_SIGNAL_LIST_EXAMPLE.signals, SECURITY_SIGNAL_DETAIL_EXAMPLE]) {
      expect(signal.project_id === null || isObjectId(signal.project_id)).toBe(true);
    }
    const noProject = (signal: SecuritySignalSummary): SecuritySignalSummary => ({ ...signal, project_id: null });
    expect(SECURITY_SIGNAL_LIST_EXAMPLE.signals.map((signal) => noProject(signal as SecuritySignalSummary))).toEqual(getListSecuritySignalsResponseMock().signals.map(noProject));
    expect({ ...SECURITY_SIGNAL_DETAIL_EXAMPLE, project_id: null }).toEqual({ ...getGetSecuritySignalResponseMock(), project_id: null });
  });

  it('opens as the Signals tab and lists the contract example', async () => {
    serveList(() => ({ ...getListSecuritySignalsResponseMock(), signals: [AFFECTED, PLATFORM] }));
    await openSignals();
    expect(screen.getByTestId('admin-security-signals-tab-signals')).toHaveAttribute('aria-selected', 'true');
    expect(await screen.findByTestId('security-signals-table')).toBeInTheDocument();
    expect(row(AFFECTED.signal_id)).toHaveTextContent('prompt.injection');
    expect(row(PLATFORM.signal_id)).toHaveTextContent('Platform');
    expect(screen.getByTestId('admin-nav-item-security-signals')).toHaveAttribute('aria-current', 'page');
  }, testTimeout(30_000));

  it('links to who holds admin roles when the document opens Access (issue 4617)', async () => {
    serveList(() => getListSecuritySignalsResponseMock());
    await openSignals();
    expect(await screen.findByTestId('admin-access-link')).toHaveAttribute('href', expect.stringContaining('/access?tab=administrators'));
  }, testTimeout(30_000));

  it('sends each filter as its request parameter', async () => {
    const queries = serveList(() => ({ signals: [], next_cursor: null }));
    await openSignals();
    await screen.findByTestId('security-signals-empty');
    expect(queries.at(-1)?.toString()).toBe('limit=50');

    fireEvent.change(screen.getByTestId('security-signals-from'), { target: { value: '2026-12-01' } });
    fireEvent.change(screen.getByTestId('security-signals-to'), { target: { value: '2026-12-07' } });
    fireEvent.change(screen.getByTestId('security-signals-category'), { target: { value: 'content' } });
    fireEvent.change(screen.getByTestId('security-signals-type'), { target: { value: 'content.jailbreak' } });
    fireEvent.change(screen.getByTestId('security-signals-severity'), { target: { value: 'high' } });
    fireEvent.change(screen.getByTestId('security-signals-minConfidence'), { target: { value: 'medium' } });
    fireEvent.change(screen.getByTestId('security-signals-project'), { target: { value: '00000007-0000-4000-8001-000000000000' } });
    fireEvent.change(screen.getByTestId('security-signals-agent'), { target: { value: '0000001f-0000-4000-8001-000000000000' } });
    fireEvent.change(screen.getByTestId('security-signals-actorRole'), { target: { value: 'affected' } });
    fireEvent.change(screen.getByTestId('security-signals-triage'), { target: { value: 'open' } });

    await waitFor(() => expect(queries.at(-1)?.get('triage_state')).toBe('open'));
    const query = queries.at(-1)!;
    expect(query.get('since')).toBe(new Date(2026, 11, 1).toISOString());
    expect(query.get('until')).toBe(new Date(2026, 11, 8).toISOString());
    expect(query.get('category')).toBe('content');
    expect(query.get('type')).toBe('content.jailbreak');
    expect(query.getAll('severity')).toEqual(['high']);
    expect(query.get('min_confidence')).toBe('medium');
    expect(query.get('project_id')).toBe('00000007-0000-4000-8001-000000000000');
    expect(query.get('agent_id')).toBe('0000001f-0000-4000-8001-000000000000');
    expect(query.get('actor_role')).toBe('affected');
    expect(screen.getByTestId('security-signals-empty')).toHaveTextContent('No signal matches these filters.');

    fireEvent.click(screen.getByTestId('security-signals-show-all'));
    await waitFor(() => expect(queries.at(-1)?.toString()).toBe('limit=50'));
  }, testTimeout(30_000));

  it('sends the platform partition as include_platform, and reads nothing while an id is malformed', async () => {
    const queries = serveList(() => ({ signals: [], next_cursor: null }));
    await openSignals();
    await screen.findByTestId('security-signals-empty');
    fireEvent.change(screen.getByTestId('security-signals-platform'), { target: { value: 'include' } });
    await waitFor(() => expect(queries.at(-1)?.get('include_platform')).toBe('true'));
    expect(queries.at(-1)?.has('project_id')).toBe(false);
    const before = queries.length;
    // Never an unfiltered list under a filter that looks applied.
    for (const value of ['12a', '-3', '1.5', '7']) {
      fireEvent.change(screen.getByTestId('security-signals-project'), { target: { value } });
      expect(await screen.findByTestId('security-signals-invalid-id')).toBeInTheDocument();
      expect(screen.queryByTestId('security-signals-table')).toBeNull();
    }
    fireEvent.change(screen.getByTestId('security-signals-project'), { target: { value: '' } });
    fireEvent.change(screen.getByTestId('security-signals-agent'), { target: { value: '0' } });
    expect(await screen.findByTestId('security-signals-invalid-id')).toBeInTheDocument();
    expect(screen.getByText('Not an id')).toBeInTheDocument();
    await new Promise((resolve) => setTimeout(resolve, 400));
    expect(queries.length).toBe(before);
  }, testTimeout(30_000));

  it('keeps the filters in the address, so a reload or Back restores them', async () => {
    const queries = serveList(() => ({ signals: [AFFECTED], next_cursor: null }));
    serveDetail(DERIVED);
    await openSignals();
    await screen.findByTestId('security-signals-table');
    fireEvent.change(screen.getByTestId('security-signals-category'), { target: { value: 'content' } });
    await waitFor(() => expect(new URLSearchParams(window.location.search).get('f_category')).toBe('content'));
    // Opening a signal keeps them.
    fireEvent.click(screen.getByTestId(`security-signal-row-${AFFECTED.signal_id}`));
    await screen.findByTestId('security-signal-drawer');
    const address = new URLSearchParams(window.location.search);
    expect(address.get('signal')).toBe(AFFECTED.signal_id);
    expect(address.get('f_category')).toBe('content');
    cleanup();
    // A fresh mount at that address reads with them.
    await mountAdmin(`/security/signals/list?f_category=content`);
    await screen.findByTestId('security-signals-list', undefined, { timeout: 15_000 });
    await waitFor(() => expect(queries.at(-1)?.get('category')).toBe('content'));
    expect(screen.getByTestId('security-signals-category')).toHaveValue('content');
  }, testTimeout(30_000));

  it('keeps its pages under a key of their own, apart from the generated list query', async () => {
    serveList(() => getListSecuritySignalsResponseMock());
    const view = renderAdminRoute(<SecuritySignalList selectedId={null} onSelect={() => undefined} />);
    await screen.findByTestId('security-signals-table');
    const keys = view.queryClient.getQueryCache().getAll().map((query) => query.queryKey);
    const list = keys.find((key) => key[0] === '/console/security_signals');
    expect(list?.at(-1)).toBe('pages');
  }, testTimeout(30_000));

  it('keeps the rows on screen while a changed filter is read', async () => {
    let release: () => void = () => undefined;
    const held = new Promise<void>((resolve) => (release = resolve));
    server.use(
      http.get(LIST, async ({ request }) => {
        if (new URL(request.url).searchParams.get('category') === 'content') await held;
        return HttpResponse.json({ signals: [AFFECTED], next_cursor: null });
      }),
    );
    await openSignals();
    await screen.findByTestId('security-signals-table');
    fireEvent.change(screen.getByTestId('security-signals-category'), { target: { value: 'content' } });
    await new Promise((resolve) => setTimeout(resolve, 500));
    expect(screen.getByTestId('security-signals-table')).toBeInTheDocument();
    expect(screen.queryByTestId('security-signals-loading')).toBeNull();
    release();
  }, testTimeout(30_000));

  it('says the range is reversed and reads nothing for it', async () => {
    const queries = serveList(() => ({ signals: [], next_cursor: null }));
    await openSignals();
    await screen.findByTestId('security-signals-empty');
    const before = queries.length;
    fireEvent.change(screen.getByTestId('security-signals-from'), { target: { value: '2026-12-09' } });
    fireEvent.change(screen.getByTestId('security-signals-to'), { target: { value: '2026-12-01' } });
    expect(await screen.findByTestId('security-signals-reversed')).toBeInTheDocument();
    await new Promise((resolve) => setTimeout(resolve, 400));
    expect(queries.length).toBe(before);
  }, testTimeout(30_000));

  it('pages with the cursor and keeps the rows already read', async () => {
    const queries = serveList((query) =>
      query.get('cursor') === 'page-2'
        ? { signals: [summary(ID.older, { type: 'access.authz_denied' })], next_cursor: null }
        : { signals: [AFFECTED], next_cursor: 'page-2' },
    );
    await openSignals();
    await screen.findByTestId('security-signals-table');
    expect(screen.getByTestId('security-signals-count')).toHaveAttribute('data-count', '1');
    fireEvent.click(screen.getByTestId('security-signals-more'));
    await screen.findByTestId(`security-signal-row-${ID.older}`);
    expect(row(AFFECTED.signal_id)).toBeInTheDocument();
    expect(queries.at(-1)?.get('cursor')).toBe('page-2');
    expect(screen.getByTestId('security-signals-count')).toHaveAttribute('data-count', '2');
    expect(screen.queryByTestId('security-signals-more')).toBeNull();
  }, testTimeout(30_000));

  it('says the list could not be read, never that it is empty', async () => {
    server.use(http.get(LIST, () => HttpResponse.json({ error: 'down' }, { status: 503 })));
    await openSignals();
    expect(await screen.findByTestId('security-signals-error')).toBeInTheDocument();
    expect(screen.queryByTestId('security-signals-empty')).toBeNull();
  }, testTimeout(30_000));
});

describe('what a signal is about', () => {
  beforeEach(() => {
    serveList(() => ({
      signals: [
        AFFECTED,
        summary(ID.jailbreak, { type: 'content.jailbreak', category: 'content', actor: { ...AFFECTED.actor, role: 'subject' } }),
        summary(ID.desktop, { type: 'content.prompt_injection', origin: 'client_attested' }),
        summary(ID.browser, { type: 'device.csp_violation', origin: 'client', actor: { ...AFFECTED.actor, role: 'subject' } }),
        summary(ID.witness, { type: 'access.authz_denied', actor: { ...AFFECTED.actor, role: 'witness' } }),
      ],
      next_cursor: null,
    }));
  });

  it('shows an affected actor as affected and never as the source', async () => {
    await openSignals();
    await screen.findByTestId('security-signals-table');
    const affected = row(AFFECTED.signal_id);
    expect(within(affected).getByTestId('security-signal-affected')).toHaveTextContent(AFFECTED.actor.id);
    expect(within(affected).getByTestId('security-signal-source')).toHaveTextContent('—');
    expect(within(affected).getByTestId('security-signal-source')).not.toHaveTextContent(AFFECTED.actor.id);
  }, testTimeout(30_000));

  it('never hides an actor of a role this build does not know', async () => {
    await openSignals();
    await screen.findByTestId('security-signals-table');
    const other = row(ID.witness);
    expect(within(other).getByTestId('security-signal-source')).toHaveTextContent(AFFECTED.actor.id);
    expect(within(other).getByTestId('security-signal-label-role')).toHaveTextContent('Actor role: witness');
  }, testTimeout(30_000));

  it("labels the caller's own jailbreak attempt as the actor's own content", async () => {
    await openSignals();
    await screen.findByTestId('security-signals-table');
    const own = row(ID.jailbreak);
    expect(within(own).getByTestId('security-signal-source')).toHaveTextContent(AFFECTED.actor.id);
    expect(within(own).getByTestId('security-signal-label-own-content')).toHaveTextContent("In the actor's own content");
    expect(within(row(AFFECTED.signal_id)).queryByTestId('security-signal-label-own-content')).toBeNull();
  }, testTimeout(30_000));

  it('labels a client-attested signal as reported by the desktop, a client one as by the browser', async () => {
    await openSignals();
    await screen.findByTestId('security-signals-table');
    expect(within(row(ID.desktop)).getByTestId('security-signal-label-desktop')).toHaveTextContent('Reported by the desktop app');
    expect(within(row(ID.browser)).getByTestId('security-signal-label-client')).toHaveTextContent(
      'Reported by the browser or a client app',
    );
    expect(within(row(AFFECTED.signal_id)).queryByTestId('security-signal-label-desktop')).toBeNull();
  }, testTimeout(30_000));
});

describe('the signal drawer', () => {
  it('shows the contributing signals of a derived signal and links the Audit Trail by project and window', async () => {
    serveList(() => ({ signals: [summary(DERIVED.signal_id, { type: DERIVED.type, derived: true })], next_cursor: null }));
    serveDetail(DERIVED);
    await openSignals();
    fireEvent.click(await screen.findByTestId(`security-signal-open-${DERIVED.signal_id}`));
    const drawer = await screen.findByTestId('security-signal-drawer');
    await within(drawer).findByTestId('security-signal-contributing');
    for (const id of DERIVED.contributing_signal_ids) {
      expect(within(drawer).getByTestId(`security-signal-contributing-${id}`)).toHaveTextContent(id);
    }
    expect(within(drawer).getByTestId('security-signal-label-source')).toBeInTheDocument();
    expect(within(drawer).getByTestId('security-signal-triage-state')).toHaveAttribute('data-state', 'new');
    // No trace id: the project and the hour either side of the signal.
    const href = new URL(within(drawer).getByTestId('security-signal-audit-link').getAttribute('href')!, 'https://x');
    expect(href.pathname).toBe('/console/audit');
    expect(href.searchParams.get('trace_id')).toBeNull();
    expect(href.searchParams.get('project_id')).toBe(DERIVED.project_id);
    expect(href.searchParams.get('date_from')).toBe('2026-12-07T08:45:00.000Z');
    expect(href.searchParams.get('date_to')).toBe('2026-12-07T10:45:00.000Z');
    // The drawer is in the address, so a reload reopens it.
    expect(new URLSearchParams(window.location.search).get('signal')).toBe(DERIVED.signal_id);
  }, testTimeout(30_000));

  it('links the Audit Trail by the trace id when the signal has one', async () => {
    serveList(() => getListSecuritySignalsResponseMock());
    serveDetail({ ...DERIVED, ...AFFECTED, signal: { ...DERIVED.signal, provenance: { kind: 'tool_result', self_supplied: false } }, contributing_signal_ids: [] });
    await openSignals();
    fireEvent.click(await screen.findByTestId(`security-signal-row-${AFFECTED.signal_id}`));
    const drawer = await screen.findByTestId('security-signal-drawer');
    const link = await within(drawer).findByTestId('security-signal-audit-link');
    const href = new URL(link.getAttribute('href')!, 'https://x');
    expect(href.searchParams.get('trace_id')).toBe(AFFECTED.correlation.trace_id);
    expect(href.searchParams.get('project_id')).toBeNull();
    expect(within(drawer).getByTestId('security-signal-label-affected')).toBeInTheDocument();
    expect(within(drawer).queryByTestId('security-signal-label-source')).toBeNull();
    expect(within(drawer).getByTestId('security-signal-field-kind')).toHaveTextContent('tool_result');
    expect(within(drawer).queryByTestId('security-signal-contributing')).toBeNull();
  }, testTimeout(30_000));

  it('labels a self-supplied provenance as the actor’s own content', async () => {
    serveList(() => getListSecuritySignalsResponseMock());
    serveDetail({ ...DERIVED, ...AFFECTED, signal: { ...DERIVED.signal, provenance: { kind: 'user_turn', self_supplied: true } }, contributing_signal_ids: [] });
    await openSignals();
    fireEvent.click(await screen.findByTestId(`security-signal-open-${AFFECTED.signal_id}`));
    const drawer = await screen.findByTestId('security-signal-drawer');
    expect(await within(drawer).findByTestId('security-signal-label-own-content')).toBeInTheDocument();
  }, testTimeout(30_000));

  it('never shows, titles, copies or addresses the evidence reference', async () => {
    const token = 'cmVmZXJlbmNl.c2lnbmF0dXJl';
    serveList(() => ({ signals: [summary(DERIVED.signal_id, { type: DERIVED.type, derived: true })], next_cursor: null }));
    serveDetail({
      ...DERIVED,
      correlation: { ...DERIVED.correlation, execution_id: 'exec-1' },
      signal: { ...DERIVED.signal, locator: { step_ref: '0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c:inputs' }, evidence: { ref: token, digest: 'sha256:abc' } },
    });
    await openSignals();
    fireEvent.click(await screen.findByTestId(`security-signal-open-${DERIVED.signal_id}`));
    const drawer = await screen.findByTestId('security-signal-drawer');
    // The reference reached the drawer: its link is shown, and the digest is.
    await within(drawer).findByTestId('security-signal-evidence-open');
    expect(within(drawer).getByTestId('security-signal-field-evidenceDigest')).toHaveTextContent('sha256:abc');
    // Text, attributes (title, href, data-*, aria-*) and the address.
    expect(document.body.innerHTML).not.toContain(token);
    expect(window.location.href).not.toContain(token);
    expect(within(drawer).queryByTestId('security-signal-field-evidenceRef')).toBeNull();
  }, testTimeout(30_000));

  it('closes the action dialog on a recorded false positive and keeps the drawer until it is closed', async () => {
    let marked = false;
    serveList(() => ({ signals: [summary(DERIVED.signal_id, { type: DERIVED.type, derived: true, triage_state: marked ? 'false_positive' : 'new' })], next_cursor: null }));
    server.use(
      http.get(`${LIST}/:signalId`, () => HttpResponse.json({ ...DERIVED, triage_state: marked ? 'false_positive' : 'new' })),
      http.post(`${LIST}/:signalId/actions/false_positive`, () => {
        marked = true;
        return HttpResponse.json({
          signal_id: DERIVED.signal_id, state: 'false_positive', reason_code: 'test_traffic', note: null,
          action: 'false_positive', suspension_id: null, response_id: null, created_at: '2026-12-13T10:00:00Z',
        });
      }),
    );
    await openSignals();
    fireEvent.click(await screen.findByTestId(`security-signal-open-${DERIVED.signal_id}`));
    const drawer = await screen.findByTestId('security-signal-drawer');
    const mark = await within(drawer).findByTestId('security-signal-action-false_positive');
    await waitFor(() => expect(mark).toBeEnabled());
    fireEvent.click(mark);
    const dialog = await screen.findByTestId('security-signal-action-dialog');
    fireEvent.change(screen.getByTestId('security-signal-action-dialog-reason'), { target: { value: 'test_traffic' } });
    const confirm = within(dialog).getByRole('button', { name: 'Mark as false positive' });
    await waitFor(() => expect(confirm).toBeEnabled());
    fireEvent.click(confirm);
    await waitFor(() => expect(screen.queryByTestId('security-signal-action-dialog')).not.toBeInTheDocument());
    // The drawer stays open on the new state; its own Close button closes it.
    await waitFor(() => expect(within(drawer).getByTestId('security-signal-triage-state')).toHaveAttribute('data-state', 'false_positive'));
    fireEvent.click(within(screen.getByRole('dialog', { name: 'Security signal' })).getByRole('button', { name: 'Close' }));
    await waitFor(() => expect(screen.queryByTestId('security-signal-drawer')).not.toBeInTheDocument());
    expect(within(row(DERIVED.signal_id)).getByTestId('security-signal-triage-chip')).toHaveAttribute('data-state', 'false_positive');
  }, testTimeout(30_000));

  it('opens a signal from its notification address', async () => {
    serveList(() => getListSecuritySignalsResponseMock());
    serveDetail(DERIVED);
    await mountAdmin(`/security/signals/${DERIVED.signal_id}`);
    const drawer = await screen.findByTestId('security-signal-drawer', undefined, { timeout: 15_000 });
    expect(drawer).toHaveAttribute('data-signal-id', DERIVED.signal_id);
    await waitFor(() => expect(window.location.pathname).toBe('/console/security/signals/list'));
  }, testTimeout(30_000));
});

describe('the project mode', () => {
  it('reads only the project routes and has no project filter', async () => {
    configureGeneratedClient({ baseUrl: 'https://elitea.example' });
    const paths: string[] = [];
    server.events.on('request:start', ({ request }) => {
      paths.push(new URL(request.url).pathname);
    });
    server.use(
      http.get('*/elitea_core/security_signals/prompt_lib/:projectId', ({ request }) => {
        expect(new URL(request.url).searchParams.get('project_id')).toBeNull();
        return HttpResponse.json(getListSecuritySignalsResponseMock());
      }),
      http.get('*/elitea_core/security_signals/prompt_lib/:projectId/:signalId', () => HttpResponse.json(DERIVED)),
    );
    renderAdminRoute(<ProjectHarness />);
    fireEvent.click(await screen.findByTestId(`security-signal-open-${AFFECTED.signal_id}`));
    await screen.findByTestId('security-signal-contributing');
    expect(screen.queryByTestId('security-signals-project')).toBeNull();
    expect(paths.filter((path) => path.includes('/console/'))).toEqual([]);
    expect(paths.some((path) => path.endsWith(`/elitea_core/security_signals/prompt_lib/00000007-0000-4000-8001-000000000000/${AFFECTED.signal_id}`))).toBe(true);
    server.events.removeAllListeners();
  }, testTimeout(30_000));
});
