/**
 * The two server searches' answers, read (issue 3994 L3/L4).
 *
 * TEXT, BECAUSE THAT IS WHAT CROSSES. The provider composes a direct tool's
 * answer to ONE message object, its `data` text (the host's
 * `ComposeResultObjects`), so the structured `results` the engine also builds
 * never reach a caller. The text is not free prose, though: every hit names
 * the marker an answer cites it by — `<wiki_page: page_key#slug>` for a
 * section, `<code_source: path:Lx-Ly>` for a symbol — and the markers are the
 * engine's own grammar, the one the reader's citation chips already parse.
 *
 *   search_wiki     1. <wiki_page: wiki_pages/a/router.md#flow> — Router › Flow (score 0.8123)
 *                      snippet…
 *   search_symbols  1. `Router` (class) <code_source: internal/api/router.go:L12-L40> [2 refs] — doc
 *
 * A line that does not read as a hit is skipped, not guessed at.
 */

/** One section the server index found. */
export interface ServerSectionHit {
  /** The tree's page id: the path under `wiki_pages/` without `.md`. */
  readonly pageId: string;
  readonly slug: string | null;
  /** `Page › Heading`, as the engine wrote it. */
  readonly place: string;
  readonly snippet: string;
}

/** One symbol the engine's symbol search found. */
export interface WikiSymbolHit {
  readonly name: string;
  /** `class`, `function`, … as the index records it. */
  readonly kind: string;
  /** The whole `<code_source: …>` marker: the code link is built from it. */
  readonly marker: string;
  readonly path: string;
  readonly startLine: number | undefined;
  readonly endLine: number | undefined;
  readonly doc: string;
}

const SECTION_LINE = /^\s*\d+\.\s+<wiki_page:\s*([^>#]+?)(?:#([^>]+))?>\s+—\s+(.*?)(?:\s+\(score [^)]*\))?\s*$/;
const SYMBOL_LINE = /^\s*\d+\.\s+`([^`]+)`\s+\(([^)]*)\)\s+(<code_source:\s*([^>]+?)>)(?:\s+\[\d+ refs?\])?(?:\s+—\s+(.*))?\s*$/;
const RANGE = /^(.*?):L(\d+)(?:-L(\d+))?$/;

/** `…/wiki_pages/architecture/router.md` → `architecture/router`. */
function pageIdOf(key: string): string {
  const at = key.lastIndexOf('wiki_pages/');
  return (at >= 0 ? key.slice(at + 'wiki_pages/'.length) : key).replace(/\.md$/i, '');
}

export function parseSectionHits(text: string): ServerSectionHit[] {
  const lines = text.split('\n');
  const hits: ServerSectionHit[] = [];
  lines.forEach((line, index) => {
    const match = SECTION_LINE.exec(line);
    if (match === null) return;
    const next = lines[index + 1] ?? '';
    // The snippet is the indented line under its hit; the next hit is not one.
    const snippet = /^\s{2,}\S/.test(next) && !SECTION_LINE.test(next) ? next.trim() : '';
    hits.push({
      pageId: pageIdOf((match[1] ?? '').trim()),
      slug: match[2]?.trim() || null,
      place: (match[3] ?? '').trim(),
      snippet,
    });
  });
  return hits;
}

function symbolHit(match: RegExpExecArray): WikiSymbolHit {
  const location = (match[4] ?? '').trim();
  const range = RANGE.exec(location);
  const start = range?.[2] === undefined ? undefined : Number(range[2]);
  const end = range?.[3] === undefined ? start : Number(range[3]);
  return {
    name: match[1] ?? '',
    kind: (match[2] ?? '').trim(),
    marker: match[3] ?? '',
    path: range?.[1] ?? location,
    startLine: start,
    endLine: end,
    doc: (match[5] ?? '').trim(),
  };
}

export function parseSymbolHits(text: string): WikiSymbolHit[] {
  const hits: WikiSymbolHit[] = [];
  for (const line of text.split('\n')) {
    const match = SYMBOL_LINE.exec(line);
    if (match !== null) hits.push(symbolHit(match));
  }
  return hits;
}
