/**
 * "Send report" on the desktop (ADR-0058 §12, E9.4b): the host's two
 * commands and the one window event that opens the dialog.
 *
 * - `telemetry_dump_preview` builds the report once (the webview's latest
 *   error, else the newest unsent crash dump) and answers its exact text;
 * - `telemetry_send_dump` posts those same bytes once (by the preview's id),
 *   at any level unless the policy forbids reporting, and marks it sent.
 *
 * The error screen (`AppErrorBoundary`'s fallback, outside the theme and the
 * i18n providers) and Settings › Troubleshoot carry only a button that asks
 * for the dialog (`requestSendReport`); the dialog itself lives in the
 * desktop shell, where the providers exist (`SendReportHost`).
 */
import type { HostInvoke } from './hostBridge';

/** The window event a "Send report" button raises; the shell's dialog listens for it. */
export const SEND_REPORT_EVENT = 'elitea:send-report';

interface ReportPreview {
  /** The id `telemetry_send_dump` sends. */
  readonly id: number;
  /** `crash`: a dump of an earlier run; `webview`: this run's error. */
  readonly source: string;
  /** Exactly the bytes a send posts. */
  readonly text: string;
}

export interface DumpPreview {
  /** The organization forbids reports: no button, the reason instead. */
  readonly forbidden: boolean;
  /** The report on offer; `null` when there is none. */
  readonly report: ReportPreview | null;
  /** Where a send goes: the deployment's address. */
  readonly destination: string | null;
}

function asPreview(answer: unknown): DumpPreview {
  const value = (answer ?? {}) as { forbidden?: unknown; report?: unknown; destination?: unknown };
  const report = value.report as Partial<ReportPreview> | null | undefined;
  const valid = typeof report?.id === 'number' && typeof report.text === 'string';
  return {
    forbidden: value.forbidden === true,
    report: valid ? { id: report.id as number, source: String(report.source ?? ''), text: report.text as string } : null,
    destination: typeof value.destination === 'string' ? value.destination : null,
  };
}

/** Build (and hold) the report on offer. Nothing is sent. */
export async function fetchDumpPreview(invoke: HostInvoke): Promise<DumpPreview> {
  return asPreview(await invoke<unknown>('telemetry_dump_preview'));
}

/** Send the previewed report `id`, as previewed. Rejects with the host's reason. */
export async function sendDump(invoke: HostInvoke, id: number): Promise<void> {
  await invoke<null>('telemetry_send_dump', { id });
}

/** Ask the shell to open the "Send report" dialog. */
export function requestSendReport(): void {
  window.dispatchEvent(new CustomEvent(SEND_REPORT_EVENT));
}
