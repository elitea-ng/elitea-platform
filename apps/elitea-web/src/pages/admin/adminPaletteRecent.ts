/**
 * The palette's recent list (issue 4202): the last 8 results chosen, kept per
 * user id in `localStorage` under the `el.` namespace, so a sign-out sweeps
 * them (`clearNamespace`, spec 5.4) and one browser shared by two operators
 * never shows one the other's.
 *
 * An entity is stored by its key and label only: the second line (an owner's
 * name, a user's email) is left out, so the list holds no more than the row it
 * was chosen from showed.
 */
import { createStorage } from '@/shared/lib/storage';

import { ENTITY_GROUPS, PALETTE_GROUPS, type PaletteEntry, type PaletteGroupId, type PaletteTarget } from './adminPaletteTypes';

/** How many results the list keeps. */
export const RECENT_LIMIT = 8;

function storageKey(userId: string): string {
  return `admin.palette.recent.${userId}`;
}

function isGroup(value: unknown): value is PaletteGroupId {
  return typeof value === 'string' && (PALETTE_GROUPS as readonly string[]).includes(value);
}

function readTarget(raw: unknown): PaletteTarget | undefined {
  if (typeof raw !== 'object' || raw === null) return undefined;
  const { to, search, hash } = raw as { to?: unknown; search?: unknown; hash?: unknown };
  if (typeof to !== 'string' || !to.startsWith('/')) return undefined;
  const pairs = typeof search === 'object' && search !== null ? Object.entries(search) : [];
  const params = Object.fromEntries(pairs.filter((pair): pair is [string, string] => typeof pair[1] === 'string'));
  return {
    to,
    ...(pairs.length > 0 ? { search: params } : {}),
    ...(typeof hash === 'string' && hash !== '' ? { hash } : {}),
  };
}

function readEntry(raw: unknown): PaletteEntry | undefined {
  if (typeof raw !== 'object' || raw === null) return undefined;
  const { key, group, label, detail, gate, target } = raw as Record<string, unknown>;
  const where = readTarget(target);
  if (typeof key !== 'string' || !isGroup(group) || typeof label !== 'string' || typeof gate !== 'string') return undefined;
  if (where === undefined) return undefined;
  return { key, group, label, gate, target: where, ...(typeof detail === 'string' && detail !== '' ? { detail } : {}) };
}

/** The user's recent results, newest first; a corrupt record reads as none. */
export function readRecent(userId: string | undefined): PaletteEntry[] {
  if (userId === undefined) return [];
  const stored = createStorage('local').getJSON<unknown[]>(storageKey(userId), (raw) => {
    if (!Array.isArray(raw)) throw new Error('not a list');
    return raw;
  });
  const entries = (stored ?? []).map(readEntry).filter((entry): entry is PaletteEntry => entry !== undefined);
  return entries.slice(0, RECENT_LIMIT);
}

/** What is kept of a chosen row. */
function kept(entry: PaletteEntry): PaletteEntry {
  const { key, group, label, gate, target, detail } = entry;
  const entity = (ENTITY_GROUPS as readonly string[]).includes(group);
  return { key, group, label, gate, target, ...(!entity && detail !== undefined ? { detail } : {}) };
}

/** Puts a chosen row first, once, and keeps the newest 8. */
export function rememberRecent(userId: string | undefined, entry: PaletteEntry): PaletteEntry[] {
  if (userId === undefined) return [];
  const next = [kept(entry), ...readRecent(userId).filter((old) => old.key !== entry.key)].slice(0, RECENT_LIMIT);
  createStorage('local').setJSON(storageKey(userId), next);
  return next;
}
