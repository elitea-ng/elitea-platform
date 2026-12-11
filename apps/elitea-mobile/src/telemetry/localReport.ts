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

/** Bumped by every change of the slot: a read that began before one does not cache its older value. */
let version = 0;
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
  const startedAt = version;
  let raw: string | null;
  try {
    raw = await getSecureItem(SECURE_KEYS.telemetryReport);
  } catch {
    return null;
  }
  const text = raw !== null && isKeptForm(raw) ? raw : null;
  // The slot changed while the read was under way (a keep or a clear): the cache already holds the newer value.
  if (version !== startedAt && cached?.workspace === workspace) return cached.text;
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
  version += 1;
  try {
    await setSecureItem(SECURE_KEYS.telemetryReport, text);
  } catch {
    return;
  }
  version += 1;
  if (boundWorkspace() === workspace) cached = { workspace, text };
  changed();
}

/**
 * Removes the slot of the bound workspace (after a send). When the delete fails the item is
 * overwritten with an empty text, which reads as no slot, so a sent report cannot be offered again;
 * false only when both failed.
 */
export async function clearLocalReport(): Promise<boolean> {
  const workspace = boundWorkspace();
  if (workspace === null) return true;
  version += 1;
  let removed = true;
  try {
    await deleteSecureItem(SECURE_KEYS.telemetryReport);
  } catch {
    try {
      await setSecureItem(SECURE_KEYS.telemetryReport, '');
    } catch {
      removed = false;
    }
  }
  version += 1;
  // Even when the keychain refused both, this session no longer offers the report it just sent.
  if (boundWorkspace() === workspace) cached = { workspace, text: null };
  changed();
  return removed;
}

export function forgetLocalReport(): void {
  version += 1;
  cached = null;
  changed();
}

// The slot belongs to the workspace: memory goes with the session (the stored item with the keychain wipe).
registerWipeHook('telemetry_local_report', forgetLocalReport);
