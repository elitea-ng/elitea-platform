/**
 * Console › Security signals › Export (ADR-0058 E5.10, issue 2412) through
 * the REAL admin router, from fixtures: a failing sink, the banner of a sink
 * with signals off (from the posture entry, and from the sink's own setting
 * when the posture cannot be read), a paused sink with its re-drive (which
 * calls the E4.16 route), "Send test event" with the receiver's answer, the
 * project sinks left out, and the 403 needs-permission state.
 */
import { HttpResponse, http } from 'msw';
import { fireEvent, screen, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import {
  getGetAuditExportSinkResponseMock,
  getGetSecuritySignalPostureMockHandler,
  getListAuditExportSinksResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import type { AuditExportSink, SecuritySignalPostureEntry } from '@/shared/api/generated/model';
import { resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import {
  SECURITY_EXPORT_OPERATOR_SINK,
  SECURITY_EXPORT_PAUSED_SINK,
} from '../../../e2e/fixtures/securityExportExample';
import { mountAdmin, setActions, setUpAccess } from './__tests__/accessHarness';

const SINKS = '*/console/audit_export/sinks';

const PAUSED: AuditExportSink = getGetAuditExportSinkResponseMock();

const OK: AuditExportSink = {
  ...PAUSED,
  id: '11111111-1111-4111-8111-111111111111',
  name: 'ok_siem',
  health: 'ok',
  paused_reason: null,
  paused_since: null,
  last_error_class: null,
  last_error_at: null,
  last_success_at: '2026-12-12T09:00:00Z',
  dead_letters: 0,
};

const FAILING: AuditExportSink = {
  ...OK,
  id: '22222222-2222-4222-8222-222222222222',
  name: 'failing_siem',
  last_error_class: 'transient',
  last_error_at: '2026-12-12T09:05:00Z',
};

function serveSinks(sinks: readonly AuditExportSink[]): void {
  server.use(http.get(SINKS, () => HttpResponse.json({ sinks, total: sinks.length })));
}

function signalsOffEntry(sink: string, reason: string): SecuritySignalPostureEntry {
  return {
    id: `sink_signals_off:${sink}`,
    source: 'export',
    reason: 'sink_signals_off',
    severity: 'info',
    message_key: 'admin.security_signals.posture.sink_signals_off',
    message: `export sink ${sink} receives no security signals (${reason})`,
    labels: [`sink:${sink}`, `switch:${reason}`],
  };
}

async function openExport(): Promise<void> {
  await mountAdmin('/security/signals/export');
  await screen.findByTestId('security-export', undefined, { timeout: 15_000 });
}

beforeEach(() => {
  setUpAccess();
  server.use(getGetSecuritySignalPostureMockHandler({ entries: [] }));
});

afterEach(() => {
  resetGeneratedClient();
  window.localStorage.clear();
});

describe('the Security signals export tab', () => {
  it('serves the visual spec fixtures that match the contract examples', () => {
    expect(SECURITY_EXPORT_PAUSED_SINK).toEqual(getGetAuditExportSinkResponseMock());
    const [listed] = getListAuditExportSinksResponseMock().sinks;
    expect({ ...SECURITY_EXPORT_OPERATOR_SINK, id: listed?.id, name: listed?.name, origin: listed?.origin }).toEqual(listed);
  });

  it('is a tab of Security signals and lists a failing sink with its facts', async () => {
    serveSinks([FAILING]);
    await openExport();
    expect(screen.getByTestId('admin-security-signals-tab-export')).toHaveAttribute('aria-selected', 'true');
    const row = await screen.findByTestId('security-export-sink-failing_siem');
    expect(row).toHaveAttribute('data-status', 'failing');
    expect(within(row).getByTestId('security-export-status')).toHaveTextContent('Failing');
    expect(within(row).getByTestId('security-export-last-error')).toHaveTextContent('A transient failure (retried)');
    expect(within(row).getByTestId('security-export-identity')).toHaveTextContent('Identified');
    expect(within(row).getByTestId('security-export-dead-letters')).toHaveTextContent('0');
    expect(within(row).getByTestId('security-export-target')).toHaveTextContent('https://siem.acme.example/in');
    expect(within(row).queryByTestId('security-export-signals-off')).toBeNull();
    expect(within(row).queryByTestId('security-export-redrive')).toBeNull();
  }, testTimeout(30_000));

  it('shows each sink\'s lag and backlog beside the last delivery (issue 3634)', async () => {
    const NO_POSITION: AuditExportSink = {
      ...OK,
      id: '33333333-3333-4333-8333-333333333333',
      name: 'new_siem',
      backlog: null,
      lag_seconds: null,
      backlog_streams: [],
    };
    // The contract examples: the paused sink is behind, the listed one at the head.
    const [listed] = getListAuditExportSinksResponseMock().sinks;
    const AT_HEAD: AuditExportSink = { ...listed!, name: 'head_siem', origin: 'operator' };
    serveSinks([AT_HEAD, PAUSED, NO_POSITION]);
    await openExport();
    // Behind the head: 42 events, the oldest waiting 6 h 50 min.
    const behind = await screen.findByTestId(`security-export-sink-${PAUSED.name}`);
    expect(within(behind).getByTestId('security-export-backlog')).toHaveTextContent('42 waiting');
    expect(within(behind).getByTestId('security-export-lag')).toHaveTextContent('6 h');
    // At the head.
    const atHead = screen.getByTestId('security-export-sink-head_siem');
    expect(within(atHead).getByTestId('security-export-backlog')).toHaveTextContent('0 waiting');
    expect(within(atHead).getByTestId('security-export-lag')).toHaveTextContent('Up to date');
    // No position yet: neither is known, and neither reads as zero.
    const fresh = screen.getByTestId('security-export-sink-new_siem');
    expect(within(fresh).getByTestId('security-export-backlog')).toHaveTextContent('—');
    expect(within(fresh).getByTestId('security-export-lag')).toHaveTextContent('—');
  }, testTimeout(30_000));

  it('shows the signals-off banner from the posture entry of the sink', async () => {
    serveSinks([OK, FAILING]);
    server.use(getGetSecuritySignalPostureMockHandler({ entries: [signalsOffEntry('ok_siem', 'upgrade_default')] }));
    await openExport();
    const off = await screen.findByTestId('security-export-sink-ok_siem');
    const banner = await within(off).findByTestId('security-export-signals-off');
    expect(banner).toHaveAttribute('data-reason', 'upgrade_default');
    expect(banner).toHaveTextContent('receives no security signals until its signals switch is turned on');
    expect(within(screen.getByTestId('security-export-sink-failing_siem')).queryByTestId('security-export-signals-off')).toBeNull();
  }, testTimeout(30_000));

  it('falls back to the sink setting for the banner when the posture cannot be read', async () => {
    serveSinks([{ ...OK, signals_enabled: false }, { ...FAILING, signals_enabled: null }]);
    server.use(http.get('*/console/security_signals/posture', () => HttpResponse.json({ error: 'down' }, { status: 503 })));
    await openExport();
    const off = await screen.findByTestId('security-export-sink-ok_siem');
    expect(await within(off).findByTestId('security-export-signals-off')).toHaveAttribute('data-reason', '');
    expect(within(screen.getByTestId('security-export-sink-failing_siem')).queryByTestId('security-export-signals-off')).toBeNull();
  }, testTimeout(30_000));

  it('shows a sink paused for a refused credential, and the re-drive calls the E4.16 route', async () => {
    serveSinks([PAUSED]);
    let redriven = '';
    server.use(
      http.post(`${SINKS}/:sinkId/dead_letters/redrive`, ({ params }) => {
        redriven = String(params['sinkId']);
        return HttpResponse.json({ sink_id: PAUSED.id, from: null, to: null, marked: 2, unserved: 0 });
      }),
    );
    await openExport();
    const row = await screen.findByTestId('security-export-sink-corp_siem');
    expect(row).toHaveAttribute('data-status', 'paused');
    expect(within(row).getByTestId('security-export-paused')).toHaveTextContent('The receiver refused the credential');
    expect(within(row).getByTestId('security-export-dead-letters')).toHaveTextContent('2');
    fireEvent.click(within(row).getByTestId('security-export-redrive'));
    expect(await within(row).findByTestId('security-export-redrive-result')).toHaveTextContent('Marked to send again at the next pass: 2.');
    expect(redriven).toBe(PAUSED.id);
  }, testTimeout(30_000));

  it('sends a test event and shows the receiver status', async () => {
    serveSinks([OK]);
    server.use(
      http.post(`${SINKS}/:sinkId/test`, () =>
        HttpResponse.json({
          sink_id: OK.id,
          event_id: '7d3f9a12-1b2c-4d5e-8f90-a1b2c3d4e5f6',
          outcome: 'refused',
          status: 401,
          message: 'the receiver refused the credential',
          delivery_seq: 0,
          tested_at: '2026-12-11T09:05:00Z',
        }),
      ),
    );
    await openExport();
    const row = await screen.findByTestId('security-export-sink-ok_siem');
    fireEvent.click(within(row).getByTestId('security-export-test'));
    const result = await within(row).findByTestId('security-export-test-result');
    expect(result).toHaveAttribute('data-outcome', 'refused');
    expect(result).toHaveTextContent('Refused: the receiver answered 401. the receiver refused the credential');
  }, testTimeout(30_000));

  it('shows the server sentence when the test is refused', async () => {
    serveSinks([OK]);
    server.use(
      http.post(`${SINKS}/:sinkId/test`, () =>
        HttpResponse.json({ error: 'a test of this sink ran less than 10 seconds ago', code: 'sink_test_rate_limited' }, { status: 429 }),
      ),
    );
    await openExport();
    const row = await screen.findByTestId('security-export-sink-ok_siem');
    fireEvent.click(within(row).getByTestId('security-export-test'));
    expect(await within(row).findByTestId('security-export-test-error')).toHaveTextContent('less than 10 seconds ago');
  }, testTimeout(30_000));

  it('leaves the project sinks out', async () => {
    serveSinks([OK, { ...FAILING, name: 'p7_team_siem', origin: 'project' }]);
    await openExport();
    expect(await screen.findByTestId('security-export-sink-ok_siem')).toBeInTheDocument();
    expect(screen.queryByTestId('security-export-sink-p7_team_siem')).toBeNull();
  }, testTimeout(30_000));

  it('says the permission is missing on a 403, never that there are no sinks', async () => {
    server.use(http.get(SINKS, () => HttpResponse.json({ error: 'forbidden' }, { status: 403 })));
    await openExport();
    expect(await screen.findByTestId('security-export-refused')).toHaveTextContent('security.export.manage');
    expect(screen.queryByTestId('security-export-empty')).toBeNull();
  }, testTimeout(30_000));

  it('says the sinks could not be read when the answer holds no list, never that none is configured', async () => {
    server.use(http.get(SINKS, () => HttpResponse.json({ total: 0 })));
    await openExport();
    expect(await screen.findByTestId('security-export-error')).toBeInTheDocument();
    expect(screen.queryByTestId('security-export-empty')).toBeNull();
  }, testTimeout(30_000));

  it('shows no signals-off banner while the posture is still being read', async () => {
    serveSinks([{ ...OK, signals_enabled: false }]);
    server.use(http.get('*/console/security_signals/posture', () => new Promise<never>(() => undefined)));
    await openExport();
    const row = await screen.findByTestId('security-export-sink-ok_siem');
    expect(within(row).queryByTestId('security-export-signals-off')).toBeNull();
  }, testTimeout(30_000));

  it('offers no re-drive for a disabled sink with dead letters', async () => {
    serveSinks([{ ...PAUSED, enabled: false, delivery: 'disabled' }]);
    await openExport();
    const row = await screen.findByTestId('security-export-sink-corp_siem');
    expect(row).toHaveAttribute('data-status', 'off');
    expect(within(row).queryByTestId('security-export-redrive')).toBeNull();
  }, testTimeout(30_000));

  it('shows the Export tab while the console document cannot be read', async () => {
    serveSinks([OK]);
    // A failed document is unknown, not "no access": the tab stays.
    server.use(http.get('*/console/capabilities', () => HttpResponse.json({ error: 'down' }, { status: 503 })));
    await mountAdmin('/security/signals/export', 0, 'security-export');
    expect(screen.getByTestId('admin-security-signals-tab-export')).toHaveAttribute('aria-selected', 'true');
  }, testTimeout(30_000));

  it('shows no Export tab to a caller without security_export_manage', async () => {
    setActions(['audit_trail_view']);
    await mountAdmin('/security/signals', 0, 'security-overview');
    expect(screen.getByTestId('admin-security-signals-tab-overview')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-security-signals-tab-export')).toBeNull();
  }, testTimeout(30_000));

  it('disables the actions for a caller without security_export_manage who opens the address', async () => {
    setActions(['audit_trail_view']);
    serveSinks([PAUSED]);
    let sent = 0;
    server.use(http.post(`${SINKS}/:sinkId/test`, () => { sent += 1; return HttpResponse.json({}); }));
    await openExport();
    const row = await screen.findByTestId('security-export-sink-corp_siem');
    expect(within(row).getByTestId('security-export-test')).toBeDisabled();
    expect(within(row).getByTestId('security-export-redrive')).toBeDisabled();
    expect(sent).toBe(0);
  }, testTimeout(30_000));

  it('says the sinks could not be read on another failure', async () => {
    server.use(http.get(SINKS, () => HttpResponse.json({ error: 'down' }, { status: 503 })));
    await openExport();
    expect(await screen.findByTestId('security-export-error')).toBeInTheDocument();
    expect(screen.queryByTestId('security-export-empty')).toBeNull();
  }, testTimeout(30_000));
});
