import type { EffectiveTelemetryLevel } from '@elitea/client-core/telemetry';

import { registerWipeHook } from '@/security/endSession';
import { SECURE_KEYS, boundWorkspace, deleteSecureItem, getSecureItem, setSecureItem } from '@/security/secureStorage';

/**
 * The person's error-reporting choice for the active workspace (ADR-0058
 * E9.5): `off`, `errors` or `errors_and_performance`, kept in secure storage
 * under the workspace (`az.telemetry.level`, so "Log out & wipe" and the
 * removal of a workspace delete it with everything else). Absent: no choice
 * made, and the policy's default applies. The Settings control that writes it
 * is E9.7 (`src/features/settings/TelemetryRow.tsx`). The first-run notice
 * (E9.7) is acknowledged once per workspace (`az.telemetry.notice`); until
 * then the reporter sends nothing.
 *
 * Read once per workspace and kept in memory; the memory is forgotten by a
 * wipe hook (end of session, workspace switch).
 */

const LEVELS: readonly EffectiveTelemetryLevel[] = ['off', 'errors', 'errors_and_performance'];

function levelOf(raw: string | null): EffectiveTelemetryLevel | null {
  return raw !== null && (LEVELS as readonly string[]).includes(raw) ? (raw as EffectiveTelemetryLevel) : null;
}

let cached: { workspace: string; level: EffectiveTelemetryLevel | null } | null = null;
const listeners = new Set<() => void>();

/** Called after the stored choice changes (a write, or a wipe), so every reader re-reads it. */
export function subscribeTelemetryLevel(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

function changed(): void {
  for (const listener of [...listeners]) listener();
}

/** The stored choice of the bound workspace, or null (none, nothing bound, or unreadable). */
export async function storedTelemetryLevel(): Promise<EffectiveTelemetryLevel | null> {
  const workspace = boundWorkspace();
  if (workspace === null) return null;
  if (cached?.workspace === workspace) return cached.level;
  let raw: string | null;
  try {
    raw = await getSecureItem(SECURE_KEYS.telemetryLevel);
  } catch {
    return null;
  }
  const level = levelOf(raw);
  if (boundWorkspace() === workspace) cached = { workspace, level };
  return level;
}

/** Stores (or with null removes) the person's choice for the bound workspace. */
export async function setStoredTelemetryLevel(level: EffectiveTelemetryLevel | null): Promise<void> {
  const workspace = boundWorkspace();
  if (workspace === null) return;
  if (level === null) await deleteSecureItem(SECURE_KEYS.telemetryLevel);
  else await setSecureItem(SECURE_KEYS.telemetryLevel, level);
  if (boundWorkspace() === workspace) cached = { workspace, level };
  changed();
}

let notice: { workspace: string; acknowledged: boolean } | null = null;

/** Whether the bound workspace's first-run notice was acknowledged (unreadable: not yet). */
export async function telemetryNoticeAcknowledged(): Promise<boolean> {
  const workspace = boundWorkspace();
  if (workspace === null) return false;
  if (notice?.workspace === workspace) return notice.acknowledged;
  let raw: string | null;
  try {
    raw = await getSecureItem(SECURE_KEYS.telemetryNotice);
  } catch {
    return false;
  }
  const acknowledged = raw === '1';
  if (boundWorkspace() === workspace) notice = { workspace, acknowledged };
  return acknowledged;
}

/** Records the notice as acknowledged for the bound workspace. A failed write shows it again next time. */
export async function acknowledgeTelemetryNotice(): Promise<void> {
  const workspace = boundWorkspace();
  if (workspace === null) return;
  if (boundWorkspace() === workspace) notice = { workspace, acknowledged: true };
  try {
    await setSecureItem(SECURE_KEYS.telemetryNotice, '1');
  } catch {
    // Kept in memory for this session only.
  }
}

export function forgetTelemetryLevel(): void {
  cached = null;
  notice = null;
  changed();
}

// The choice belongs to the workspace: memory goes with the session (the stored item with the keychain wipe).
registerWipeHook('telemetry_level', forgetTelemetryLevel);
