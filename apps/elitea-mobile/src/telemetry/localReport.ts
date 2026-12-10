import { TELEMETRY_BOUNDS, scrubReport, utf8Length, type TelemetryReport } from '@elitea/client-core/telemetry';

import { registerWipeHook } from '@/security/endSession';
import { SECURE_KEYS, boundWorkspace, deleteSecureItem, getSecureItem, setSecureItem } from '@/security/secureStorage';

/**
 * The local report slot (ADR-0058 §12, E9.14): the latest scrubbed error report of the active
 * workspace, kept in secure storage (`az.telemetry.report`) at any level, `off` included. It is
 * sent only when the person presses "Send report" and has seen the text (`SendReportSheet`).
 *
 * - The slot holds the TEXT that would be sent: the JSON of a `scrubReport` result, at
 *   most 16 KiB. The preview shows this text and the send posts this text, so they are the same
 *   bytes. It never holds a raw error: `keepLocalReport` takes a `TelemetryReport` and stores only
 *   what `scrubReport` leaves, and a text read back that is not exactly the scrubbed form of
 *   itself (a tampered or older item) is treated as no slot.
 * - It is wiped with the workspace (`endSession`, the removal of a workspace: the key is in
 *   `SECURE_KEYS`) and forgotten in memory on a switch (the wipe hook).
 */

const MAX_BYTES = TELEMETRY_BOUNDS.body;

let cached: { workspace: string; text: string | null } | null = null;
const listeners = new Set<() => void>();

/** Called after the slot changes (kept, cleared, wiped), so every reader re-reads it. */
export function subscribeLocalReport(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

function changed(): void {
  for (const listener of [...listeners]) listener();
}

/**
 * The text of a report as it is kept, shown and sent: the scrubbed report as indented JSON (so
 * the preview reads), or compact JSON when the indented one would pass the body bound.
 */
export function reportText(report: TelemetryReport): string {
  const scrubbed = scrubReport(report);
  const readable = JSON.stringify(scrubbed, null, 2);
  return utf8Length(readable) <= MAX_BYTES ? readable : JSON.stringify(scrubbed);
}

/** Whether `text` is exactly the scrubbed form of itself and within the body bound. */
function isKeptForm(text: string): boolean {
  if (utf8Length(text) > MAX_BYTES) return false;
  try {
    const parsed: unknown = JSON.parse(text);
    return parsed !== null && typeof parsed === 'object' && !Array.isArray(parsed) && reportText(parsed as TelemetryReport) === text;
  } catch {
    return false;
  }
}

/** The kept text of the bound workspace, or null (none, nothing bound, or unreadable). */
export async function getLocalReport(): Promise<string | null> {
  const workspace = boundWorkspace();
  if (workspace === null) return null;
  if (cached?.workspace === workspace) return cached.text;
  let raw: string | null;
  try {
    raw = await getSecureItem(SECURE_KEYS.telemetryReport);
  } catch {
    return null;
  }
  const text = raw !== null && isKeptForm(raw) ? raw : null;
  if (boundWorkspace() === workspace) cached = { workspace, text };
  return text;
}

/** Keeps `report` (scrubbed again here) as the latest of the bound workspace. Never throws. */
export async function keepLocalReport(report: TelemetryReport): Promise<void> {
  const workspace = boundWorkspace();
  if (workspace === null) return;
  const text = reportText(report);
  if (utf8Length(text) > MAX_BYTES) return;
  // The same error again (a loop) is not written again.
  if (cached?.workspace === workspace && cached.text === text) return;
  try {
    await setSecureItem(SECURE_KEYS.telemetryReport, text);
  } catch {
    return;
  }
  if (boundWorkspace() === workspace) cached = { workspace, text };
  changed();
}

/** Removes the slot of the bound workspace (after a send). A failed delete leaves it and returns false. */
export async function clearLocalReport(): Promise<boolean> {
  const workspace = boundWorkspace();
  if (workspace === null) return true;
  try {
    await deleteSecureItem(SECURE_KEYS.telemetryReport);
  } catch {
    return false;
  }
  if (boundWorkspace() === workspace) cached = { workspace, text: null };
  changed();
  return true;
}

export function forgetLocalReport(): void {
  cached = null;
  changed();
}

// The slot belongs to the workspace: memory goes with the session (the stored item with the keychain wipe).
registerWipeHook('telemetry_local_report', forgetLocalReport);
