/**
 * The page tree of one wiki version (issue 3984): sections and pages in
 * reading order, with human titles and a failed mark.
 *
 * THREE SOURCES, best first:
 *
 *   1. a manifest v3 page entry (issue 3985) — `{key, title, section,
 *      section_title, order, status}` — when the engine wrote one;
 *   2. the structure file (`readStructure`) — section names, titles, order;
 *   3. the key itself — `wiki_pages/{section}/{page}.md`, title-cased.
 *
 * `README.md` is pinned first as the Overview. A FAILED page is one the v3
 * entry marks failed, or (v2) an empty object: the engine writes a failed
 * page as an empty file, so its size in the listing is the only record.
 */
import type { StructureTitles } from './wikiStructure';

export interface WikiTreePage {
  /** The deep-link id: the path under `wiki_pages/` without `.md`, e.g. `architecture/router`. */
  readonly id: string;
  /** The page entry as the manifest names it: what is fetched and attached as chat context. */
  readonly key: string;
  readonly title: string;
  /** The README, shown as "Overview". */
  readonly overview: boolean;
  readonly failed: boolean;
  readonly sectionId: string | null;
}

export interface WikiTreeSection {
  /** The section directory; empty for pages that sit directly under `wiki_pages/`. */
  readonly id: string;
  readonly title: string;
  readonly pages: readonly WikiTreePage[];
}

export interface WikiTree {
  readonly overview: WikiTreePage | null;
  readonly sections: readonly WikiTreeSection[];
  /** Every page in reading order: Overview, then each section's pages. Prev/next walks this. */
  readonly order: readonly WikiTreePage[];
}

export interface BuildWikiTreeInput {
  readonly wikiId: string;
  /** The manifest's `pages`: strings (v2) or objects (v3). */
  readonly pages: readonly unknown[];
  /** Object sizes by key, from the bucket listing. */
  readonly sizes?: ReadonlyMap<string, number>;
  readonly structure?: StructureTitles | null;
}

interface Entry {
  readonly key: string;
  readonly title?: string;
  readonly sectionTitle?: string;
  readonly order?: number;
  readonly failed?: boolean;
}

function str(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() !== '' ? value : undefined;
}

/** A manifest page entry, either form. Not a key at all: skipped. */
function readEntry(value: unknown): Entry | null {
  if (typeof value === 'string') return value === '' ? null : { key: value };
  if (typeof value !== 'object' || value === null) return null;
  const item = value as Record<string, unknown>;
  const key = str(item.key);
  if (key === undefined) return null;
  const title = str(item.title);
  const sectionTitle = str(item.section_title);
  return {
    key,
    ...(title === undefined ? {} : { title }),
    ...(sectionTitle === undefined ? {} : { sectionTitle }),
    ...(typeof item.order === 'number' ? { order: item.order } : {}),
    ...(item.status === 'failed' ? { failed: true } : {}),
  };
}

/** The path under `wiki_pages/`, or the key without its wiki prefix. */
function relativePath(key: string, wikiId: string): string {
  const marker = key.lastIndexOf('wiki_pages/');
  if (marker >= 0) return key.slice(marker + 'wiki_pages/'.length);
  return wikiId !== '' && key.startsWith(`${wikiId}/`) ? key.slice(wikiId.length + 1) : key;
}

/** `request-flow` → `Request Flow`: the slug, title-cased. */
export function titleFromSlug(slug: string): string {
  const words = slug
    .replace(/\.md$/i, '')
    .split(/[-_\s]+/)
    .filter(Boolean)
    .map((word) => `${word.charAt(0).toUpperCase()}${word.slice(1)}`);
  return words.length === 0 ? slug : words.join(' ');
}

/** The object key a manifest entry is stored under, as the listing names it. */
function objectKey(key: string, wikiId: string): string {
  return wikiId === '' || key.startsWith(`${wikiId}/`) ? key : `${wikiId}/${key}`;
}

interface Placed extends WikiTreePage {
  /** The v3 entry's or the structure file's order; null for a page neither places. */
  readonly rank: number | null;
  /** Position in the manifest: the tie-break, and the order of unplaced pages. */
  readonly index: number;
  readonly sectionTitle: string;
}

/** Where a key sits: its path under `wiki_pages/`, its file name and its section directory. */
function locate(key: string, wikiId: string): { path: string; file: string; sectionId: string } {
  const path = relativePath(key, wikiId);
  const parts = path.split('/');
  return { path, file: parts.at(-1) ?? path, sectionId: parts.slice(0, -1).join('/') };
}

function isFailed(entry: Entry, input: BuildWikiTreeInput): boolean {
  return entry.failed ?? input.sizes?.get(objectKey(entry.key, input.wikiId)) === 0;
}

/** The v3 entry's title, else the structure's, else the file name title-cased. */
function titleOf(entry: Entry, structureTitle: string | undefined, file: string): string {
  if (entry.title !== undefined) return entry.title;
  return structureTitle === undefined || structureTitle === '' ? titleFromSlug(file) : structureTitle;
}

function place(entry: Entry, index: number, input: BuildWikiTreeInput): Placed {
  const { path, file, sectionId } = locate(entry.key, input.wikiId);
  const fromStructure = input.structure?.pages.get(path);
  return {
    id: path.replace(/\.md$/i, ''),
    key: entry.key,
    title: titleOf(entry, fromStructure?.title, file),
    overview: path.toLowerCase() === 'readme.md',
    failed: isFailed(entry, input),
    sectionId: sectionId === '' ? null : sectionId,
    rank: entry.order ?? fromStructure?.order ?? null,
    index,
    sectionTitle: entry.sectionTitle ?? input.structure?.sections.get(sectionId) ?? titleFromSlug(sectionId),
  };
}

/**
 * One scale: placed pages by their order, then pages nothing placed (a name
 * the structure file does not know) after them, each in manifest order.
 */
function byRank(a: Placed, b: Placed): number {
  if (a.rank !== null && b.rank !== null) return a.rank - b.rank || a.index - b.index;
  if (a.rank !== null) return -1;
  if (b.rank !== null) return 1;
  return a.index - b.index;
}

function strip(page: Placed): WikiTreePage {
  return {
    id: page.id,
    key: page.key,
    title: page.title,
    overview: page.overview,
    failed: page.failed,
    sectionId: page.sectionId,
  };
}

/** Sections in the order their first page appears, pages in rank order inside each. */
function group(pages: readonly Placed[]): WikiTreeSection[] {
  const sections = new Map<string, { title: string; pages: WikiTreePage[] }>();
  for (const page of pages) {
    const id = page.sectionId ?? '';
    const section = sections.get(id) ?? { title: id === '' ? '' : page.sectionTitle, pages: [] };
    section.pages.push(strip(page));
    sections.set(id, section);
  }
  return [...sections].map(([id, section]) => ({ id, title: section.title, pages: section.pages }));
}

export function buildWikiTree(input: BuildWikiTreeInput): WikiTree {
  const placed = input.pages
    .map(readEntry)
    .filter((entry): entry is Entry => entry !== null)
    .map((entry, index) => place(entry, index, input))
    .sort(byRank);
  const readme = placed.find((page) => page.overview);
  const overview = readme === undefined ? null : strip(readme);
  const sections = group(placed.filter((page) => !page.overview));
  const order = [...(overview === null ? [] : [overview]), ...sections.flatMap((section) => section.pages)];
  return { overview, sections, order };
}
