/**
 * The bundled whats-new list.
 *
 * One JSON file, newest first, one line per entry: { date, order, text }.
 * The greeting shows the latest three; the /elitea-whats-new command shows
 * the full list; /elitea-status shows the same three. A missing or malformed
 * entry is skipped — the greeting never blocks startup.
 */
import { readFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

export interface LatestEntry {
  date: string;
  order: number;
  text: string;
}

function stateFilePath(): string {
  const here = dirname(fileURLToPath(import.meta.url));
  return join(here, "..", "whats-new.json");
}

/** Load the bundled list; returns only valid entries, newest first. */
export async function loadWhatsNew(): Promise<LatestEntry[]> {
  let raw: unknown;
  try {
    raw = JSON.parse(await readFile(stateFilePath(), "utf8"));
  } catch {
    return [];
  }
  if (!Array.isArray(raw)) return [];
  const entries: LatestEntry[] = [];
  for (const item of raw) {
    if (typeof item !== "object" || item === null) continue;
    const record = item as Record<string, unknown>;
    if (typeof record.date !== "string" || typeof record.text !== "string") continue;
    if (!/^\d{4}-\d{2}-\d{2}$/.test(record.date)) continue;
    if (record.text.trim().length === 0) continue;
    const order = typeof record.order === "number" && Number.isFinite(record.order) ? record.order : 0;
    entries.push({ date: record.date, order, text: record.text.trim() });
  }
  // Newest first by date, then by order (higher first). Ties keep file order
  // (Array.prototype.sort is stable).
  entries.sort((a, b) => (a.date === b.date ? b.order - a.order : a.date < b.date ? 1 : -1));
  return entries;
}

/** The three entries the greeting shows. */
export function latestEntries(entries: LatestEntry[], count = 3): LatestEntry[] {
  return entries.slice(0, count);
}

export function formatGreeting(entries: LatestEntry[]): string {
  const lines = ["Welcome back to Elitea in Pi — what's new:"];
  if (entries.length === 0) return "Welcome back to Elitea in Pi";
  for (const entry of entries) lines.push(`• ${entry.text}`);
  return lines.join("\n");
}

export function formatWhatsNew(entries: LatestEntry[]): string {
  if (entries.length === 0) return "No whats-new entries.";
  return entries.map((e) => `${e.date}  ${e.text}`).join("\n");
}
