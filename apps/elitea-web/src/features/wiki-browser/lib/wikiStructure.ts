/**
 * The engine's `{wiki_id}/analysis/wiki_structure_{YYYYmmdd_HHMMSS}.json`,
 * read for what the manifest (v2) does not carry: human section names, page
 * titles and their order (issue 3984).
 *
 * The file is `{wiki_title, sections: [{section_name, pages: [{page_name,
 * page_content}]}]}` (`services/elitea-deepwiki-engine/src/wiki/export.rs`).
 * `page_name` is the FILE name the page was written under; the page's title
 * is its content's first heading. A section directory is the section name
 * through the engine's `_create_safe_filename` slug, reproduced below.
 */
import { parseWikiDocument } from '@/entities/wiki';

/** What the tree takes from a structure file, keyed by `section-dir/page-file`. */
export interface StructureTitles {
  readonly sections: ReadonlyMap<string, string>;
  readonly pages: ReadonlyMap<string, { readonly title: string; readonly order: number }>;
}

/** The engine's `MAX_SLUG_CHARS`. */
const MAX_SLUG_CHARS = 100;

/**
 * `_create_safe_filename` (export.rs): drop everything but word characters,
 * whitespace and `-`, collapse `-`/whitespace runs to one `-`, strip `-`,
 * lower-case, cap at 100 characters; an empty name is `section`.
 */
export function engineSlug(name: string, empty = 'section'): string {
  const slug = name
    .replace(/[^\p{L}\p{N}_\s-]/gu, '')
    .replace(/[-\s]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .toLowerCase();
  // Code points, as the engine's Rust `chars().take(100)` counts them.
  const capped = Array.from(slug).slice(0, MAX_SLUG_CHARS).join('');
  return capped === '' ? empty : capped;
}

const STRUCTURE_KEY = /\/analysis\/wiki_structure_(\d{8})_(\d{6})\.json$/;

function stampOf(key: string): number | null {
  const match = STRUCTURE_KEY.exec(key);
  if (match === null) return null;
  const [, day = '', time = ''] = match;
  const iso = `${day.slice(0, 4)}-${day.slice(4, 6)}-${day.slice(6, 8)}T${time.slice(0, 2)}:${time.slice(2, 4)}:${time.slice(4, 6)}Z`;
  const ms = Date.parse(iso);
  return Number.isNaN(ms) ? null : ms;
}

/** Slack between the structure export and the manifest's `created_at`, written at the end of the same run. */
const SAME_RUN_MS = 10 * 60 * 1000;

/**
 * The structure file of THIS version. Every run of a wiki writes one, so a
 * wiki generated twice has two: the newest one written no later than the
 * manifest (plus the run's slack) is this version's; with no usable time, the
 * newest of all.
 */
export function structureKeyFor(keys: readonly string[], wikiId: string, createdAt: string | undefined): string | null {
  const candidates = keys
    .filter((key) => key.startsWith(`${wikiId}/analysis/wiki_structure_`))
    .map((key) => ({ key, stamp: stampOf(key) }))
    .filter((entry): entry is { key: string; stamp: number } => entry.stamp !== null)
    .sort((a, b) => b.stamp - a.stamp);
  const created = createdAt === undefined ? Number.NaN : Date.parse(createdAt);
  if (Number.isNaN(created)) return candidates[0]?.key ?? null;
  const own = candidates.find((entry) => entry.stamp <= created + SAME_RUN_MS);
  return (own ?? candidates[0])?.key ?? null;
}

function record(value: unknown): Record<string, unknown> | null {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : null;
}

function text(value: unknown): string {
  return typeof value === 'string' ? value : '';
}

/** A page's title: the first heading of its content, else none. */
const FENCE = /^ {0,3}(`{3,}|~{3,})/;
const ATX = /^ {0,3}#{1,6}[ \t]+\S/;

/** The first heading line outside a fenced block, by a line scan: the whole page is never lexed. */
function firstHeadingLine(content: string): string | null {
  let fence: string | null = null;
  for (const line of content.split('\n')) {
    const marker = FENCE.exec(line)?.[1];
    if (marker !== undefined) {
      // CommonMark: a fence closes on the same character, at least as long.
      if (fence === null) fence = marker;
      else if (marker[0] === fence[0] && marker.length >= fence.length) fence = null;
      continue;
    }
    if (fence === null && ATX.test(line)) return line;
  }
  return null;
}

/** The page's first heading, cleaned the way the reader cleans it. */
function pageTitle(content: string): string {
  const line = firstHeadingLine(content);
  return line === null ? '' : (parseWikiDocument(line).headings[0]?.label ?? '');
}

/** Read a structure file into title maps. Anything malformed is skipped, never thrown. */
export function readStructure(structure: Record<string, unknown> | null | undefined): StructureTitles {
  const sections = new Map<string, string>();
  const pages = new Map<string, { title: string; order: number }>();
  const list = Array.isArray(structure?.sections) ? structure.sections : [];
  let order = 0;
  for (const entry of list) {
    const section = record(entry);
    if (section === null) continue;
    const name = text(section.section_name);
    const dir = engineSlug(name);
    if (name !== '' && !sections.has(dir)) sections.set(dir, name);
    for (const item of Array.isArray(section.pages) ? section.pages : []) {
      const page = record(item);
      const file = text(page?.page_name);
      if (file === '') continue;
      pages.set(`${dir}/${file}`, { title: pageTitle(text(page?.page_content)), order });
      order += 1;
    }
  }
  return { sections, pages };
}
