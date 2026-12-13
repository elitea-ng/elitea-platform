/**
 * The rules of the Export tab (ADR-0058 section 6, E5.10, issue 2412),
 * apart from the components so each is tested on its own.
 *
 * - Which sinks the tab lists: the operator and administrator sinks. The
 *   read route also returns the projects' own sinks (E4.13a); those belong
 *   to each project, not to this console.
 * - A sink's status, from the record the route returns: `off` when the
 *   export does not deliver to it, `paused` while the receiver refuses the
 *   credential (E4.16), `failing` when the last failure is newer than the
 *   last delivery (the posture route's rule), else `ok`.
 * - Whether a sink receives no signals: the posture route's
 *   `sink_signals_off` entries are the effective switch (the whole-feature
 *   gate, the environment variable, the sink's own setting and the install
 *   default). Without them (the posture read failed) the sink's own setting
 *   `signals_enabled === false` is the fallback.
 * - Who sees the tab (`exportTabVisible`) and who may run its actions
 *   (`exportActionsWritable`): one selector each, so the gate changes in one
 *   line when the console names an export action.
 */
import type { AuditExportSink, SecuritySignalPostureEntry } from '@/shared/api/generated/model';

import type { AdminConsole } from './api/adminConsoleApi';

/** The origins this tab lists. */
const EXPORT_TAB_ORIGINS: ReadonlySet<AuditExportSink['origin']> = new Set(['operator', 'administrator']);

/** The operator and administrator sinks, in the server's order. */
export function exportTabSinks(sinks: readonly AuditExportSink[]): AuditExportSink[] {
  return sinks.filter((sink) => EXPORT_TAB_ORIGINS.has(sink.origin));
}

export type ExportSinkStatus = 'ok' | 'failing' | 'paused' | 'off';

/** The status of one sink. */
export function exportSinkStatus(sink: AuditExportSink): ExportSinkStatus {
  if (sink.delivery !== 'active') return 'off';
  if (sink.health === 'paused') return 'paused';
  if (sink.last_error_at != null && (sink.last_success_at == null || Date.parse(sink.last_error_at) > Date.parse(sink.last_success_at))) {
    return 'failing';
  }
  return 'ok';
}

/**
 * Whether the re-drive is offered: the sink holds dead letters, or it is
 * paused, and the export delivers to it. No relay sends the dead letters of
 * a sink that is not delivering (the route refuses a disabled one with
 * `redrive_sink_disabled`).
 */
export function offersRedrive(sink: AuditExportSink): boolean {
  return sink.delivery === 'active' && (sink.dead_letters > 0 || sink.health === 'paused');
}

/** The value of the `name:` label of a posture entry; `undefined` when it has none. */
function labelValue(entry: SecuritySignalPostureEntry, name: string): string | undefined {
  const prefix = `${name}:`;
  return entry.labels.find((label) => label.startsWith(prefix))?.slice(prefix.length);
}

export interface SignalsOff {
  /** The posture route's switch reason (`switch:` label); `undefined` from the fallback. */
  readonly reason: string | undefined;
}

/**
 * Whether the sink receives no signals; `null` when it does. `posture` is
 * the posture route's entries, `undefined` when they could not be read.
 */
export function sinkSignalsOff(
  sink: AuditExportSink,
  posture: readonly SecuritySignalPostureEntry[] | undefined,
): SignalsOff | null {
  if (posture === undefined) return sink.signals_enabled === false ? { reason: undefined } : null;
  const entry = posture.find((item) => item.reason === 'sink_signals_off' && labelValue(item, 'sink') === sink.name);
  return entry === undefined ? null : { reason: labelValue(entry, 'switch') };
}

/**
 * Who sees the Export tab. Today: whoever opens Security signals (the item
 * needs `security.signals.view`); while the document is unknown (pending or
 * failed) the tab shows, because a failed read must not read as no access; the sink route itself needs
 * `security.export.manage`, and a 403 from it renders the needs-permission
 * state. When the console names an export action this becomes
 * `adminConsole.holdsAction(<action>) === true`.
 */
export function exportTabVisible(adminConsole: AdminConsole): boolean {
  return adminConsole.itemLevel('security-signals') !== null;
}

/**
 * Whether "Send test event" and the re-drive may send. Today the console
 * names no export action, and the actions show only after the sink read
 * (itself gated on `security.export.manage`) answered, so they send and the
 * server decides. When the console names one this becomes
 * `adminConsole.holdsAction(<action>) !== false`.
 */
export function exportActionsWritable(adminConsole: AdminConsole): boolean {
  return adminConsole.status !== 'refused';
}
