/**
 * "Send report" on the desktop (ADR-0058 §12, E9.4b): the host's two
 * commands and the one window event that opens the dialog.
 *
 * - `telemetry_dump_preview` builds the report once (the newest unsent crash
 *   dump) and answers its exact text, held under an id for the send; a
 *   button that only asks whether there is a report holds nothing
 *   (`checkDumpOffered`), so it never takes the dialog's preview;
 * - `telemetry_send_dump` posts those same bytes once (by the preview's id),
 *   at any level unless the policy forbids reporting, and marks the dump
 *   sent. A send that fails keeps the report held, so Send can be tried again.
 *
 * The error screens (`AppErrorBoundary`'s fallback, outside the theme and the
 * i18n providers, and a route's `RouteError`) and Settings › Troubleshoot carry only a button that asks
 * for the dialog (`requestSendReport`); the dialog itself lives in the
 * desktop shell, where the providers exist (`SendReportHost`).
 */
import type { HostInvoke } from './hostBridge';

/** The window event a "Send report" button raises; the shell's dialog listens for it. */
export const SEND_REPORT_EVENT = 'elitea:send-report';

interface ReportPreview {
  /** The id `telemetry_send_dump` sends. */
  readonly id: number;
  /** `crash`: a dump of an earlier run. */
  readonly source: string;
  /** Exactly the bytes a send posts. */
  readonly text: string;
}

export interface DumpPreview {
  /** The organization forbids reports: no button, the reason instead. */
  readonly forbidden: boolean;
  /** No policy is stored yet (before the first sign-in): nothing is offered, and no reason is claimed. */
  readonly noPolicy: boolean;
  /** The report on offer; `null` when there is none. */
  readonly report: ReportPreview | null;
  /** Where a send goes: the deployment's address. */
  readonly destination: string | null;
}

function asPreview(answer: unknown): DumpPreview {
  const value = (answer ?? {}) as { forbidden?: unknown; no_policy?: unknown; report?: unknown; destination?: unknown };
  const report = value.report as Partial<ReportPreview> | null | undefined;
  const valid = typeof report?.id === 'number' && typeof report.text === 'string';
  return {
    forbidden: value.forbidden === true,
    noPolicy: value.no_policy === true,
    report: valid ? { id: report.id, source: String(report.source ?? ''), text: report.text } : null,
    destination: typeof value.destination === 'string' ? value.destination : null,
  };
}

/** Build (and hold) the report on offer, for the dialog. Nothing is sent. */
export async function fetchDumpPreview(invoke: HostInvoke): Promise<DumpPreview> {
  return asPreview(await invoke<unknown>('telemetry_dump_preview', { hold: true }));
}

/** Whether there is a report on offer, for a button: nothing is held, so the dialog's preview stays the one a send names. */
export async function checkDumpOffered(invoke: HostInvoke): Promise<DumpPreview> {
  return asPreview(await invoke<unknown>('telemetry_dump_preview', { hold: false }));
}

/** Send the previewed report `id`, as previewed. Rejects with the host's reason. */
export async function sendDump(invoke: HostInvoke, id: number): Promise<void> {
  await invoke<null>('telemetry_send_dump', { id });
}

/** Ask the shell to open the "Send report" dialog. */
export function requestSendReport(): void {
  window.dispatchEvent(new CustomEvent(SEND_REPORT_EVENT));
}
