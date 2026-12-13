import { describe, expect, it } from 'vitest';

import { getGetAuditExportSinkResponseMock } from '@/shared/api/generated/admin/admin.msw';
import type { AuditExportSink, SecuritySignalPostureEntry } from '@/shared/api/generated/model';

import type { AdminConsole } from './api/adminConsoleApi';
import {
  exportActionsWritable,
  exportSinkStatus,
  exportTabSinks,
  exportTabVisible,
  offersRedrive,
  sinkSignalsOff,
} from './securityExportModel';

const BASE: AuditExportSink = {
  ...getGetAuditExportSinkResponseMock(),
  health: 'ok',
  paused_reason: null,
  paused_since: null,
  last_error_class: null,
  last_error_at: null,
  last_success_at: '2026-12-12T09:00:00Z',
  dead_letters: 0,
};

function sink(patch: Partial<AuditExportSink>): AuditExportSink {
  return { ...BASE, ...patch };
}

function postureOff(name: string): SecuritySignalPostureEntry {
  return {
    id: `sink_signals_off:${name}`,
    source: 'export',
    reason: 'sink_signals_off',
    severity: 'info',
    message_key: 'admin.security_signals.posture.sink_signals_off',
    message: '',
    labels: [`sink:${name}`, 'switch:sink_setting'],
  };
}

describe('exportTabSinks', () => {
  it('keeps the operator and administrator sinks in order and drops the project sinks', () => {
    const sinks = [
      sink({ name: 'a', origin: 'administrator' }),
      sink({ name: 'p7_b', origin: 'project' }),
      sink({ name: 'webhook', origin: 'operator' }),
    ];
    expect(exportTabSinks(sinks).map((item) => item.name)).toEqual(['a', 'webhook']);
  });
});

describe('exportSinkStatus', () => {
  it('reads off, paused, failing and ok', () => {
    expect(exportSinkStatus(sink({ delivery: 'disabled', health: 'paused' }))).toBe('off');
    expect(exportSinkStatus(sink({ health: 'paused' }))).toBe('paused');
    expect(exportSinkStatus(sink({ last_error_at: '2026-12-12T09:01:00Z', last_error_class: 'transient' }))).toBe('failing');
    expect(exportSinkStatus(sink({ last_error_at: '2026-12-12T08:59:00Z', last_error_class: 'transient' }))).toBe('ok');
    expect(exportSinkStatus(sink({ last_success_at: null, last_error_at: '2026-12-12T08:59:00Z' }))).toBe('failing');
    expect(exportSinkStatus(BASE)).toBe('ok');
  });
});

describe('offersRedrive', () => {
  it('offers the re-drive for dead letters or a pause only', () => {
    expect(offersRedrive(BASE)).toBe(false);
    expect(offersRedrive(sink({ dead_letters: 1 }))).toBe(true);
    expect(offersRedrive(sink({ health: 'paused' }))).toBe(true);
    expect(offersRedrive(sink({ dead_letters: 3, delivery: 'disabled' }))).toBe(false);
    expect(offersRedrive(sink({ health: 'paused', delivery: 'administrator_sinks_disabled' }))).toBe(false);
  });
});

describe('sinkSignalsOff', () => {
  it('reads the posture entry of the sink by its name', () => {
    expect(sinkSignalsOff(BASE, [postureOff('corp_siem')])).toEqual({ reason: 'sink_setting' });
    expect(sinkSignalsOff(BASE, [postureOff('other')])).toBeNull();
    // The posture is the effective switch: an explicit false that the
    // posture does not list is not banner-worthy.
    expect(sinkSignalsOff(sink({ signals_enabled: false }), [])).toBeNull();
  });

  it('falls back to the sink setting when the posture is unknown', () => {
    expect(sinkSignalsOff(sink({ signals_enabled: false }), undefined)).toEqual({ reason: undefined });
    expect(sinkSignalsOff(sink({ signals_enabled: null }), undefined)).toBeNull();
    expect(sinkSignalsOff(sink({ signals_enabled: true }), undefined)).toBeNull();
  });
});

describe('exportTabVisible', () => {
  it('follows the Security signals item', () => {
    const at = (level: 'read' | null | undefined): AdminConsole => ({ itemLevel: () => level }) as unknown as AdminConsole;
    expect(exportTabVisible(at('read'))).toBe(true);
    expect(exportTabVisible(at(null))).toBe(false);
    // Unknown (pending or failed) is not no access.
    expect(exportTabVisible(at(undefined))).toBe(true);
  });
});

describe('exportActionsWritable', () => {
  it('lets the server decide unless the console document was refused', () => {
    const at = (status: AdminConsole['status']): AdminConsole => ({ status }) as unknown as AdminConsole;
    expect(exportActionsWritable(at('success'))).toBe(true);
    expect(exportActionsWritable(at('pending'))).toBe(true);
    expect(exportActionsWritable(at('error'))).toBe(true);
    expect(exportActionsWritable(at('refused'))).toBe(false);
  });
});
