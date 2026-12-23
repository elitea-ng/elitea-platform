/**
 * The citation markers the DeepWiki engine writes into a page, read back as
 * data (issue 3983).
 *
 * The page prompt (`services/elitea-deepwiki-engine/src/wiki/prompts/
 * page_content_v3_tone_adjusted.txt`) asks the model for four forms, and the
 * line numbers in them are real — they come from the index's line map:
 *
 *   1. `` `Sym` (L45-L120) in `<code_source: path>` ``
 *   2. `<code_source: path:L45-L120>` and a bare `<code_source: path>`
 *   3. `# From: <code_source: path>` as the first line of a code block,
 *      optionally followed by a `# Sym (Lx-Ly)` line (read by `wikiDocument`)
 *   4. `<document_source: docs/x.md:L12-L40>`
 *
 * and, once the engine emits it, `<wiki_page: key#slug>`.
 *
 * THE SHAPE FOLLOWS THE INVENTORY ASK PARSER (`{kind: 'file', source, path}`,
 * PR 3976), extended with a line range, the cited symbol and a `wiki_page`
 * kind, so a shared source chip can render either.
 */

/** One cited source. Line numbers are 1-based and inclusive. */
export type WikiCitation =
  | {
      readonly kind: 'file';
      readonly source: 'code' | 'document';
      /**
       * The repository path. EMPTY when the marker named a symbol and lines but
       * no file — a heading such as `` ## `Registry` (L24-L81) `` does that.
       */
      readonly path: string;
      readonly startLine?: number;
      readonly endLine?: number;
      readonly symbol?: string;
    }
  | { readonly kind: 'wiki_page'; readonly page: string; readonly slug?: string };

/** A citation and where its marker sits in the text it was read from. */
interface LocatedCitation {
  readonly citation: WikiCitation;
  readonly start: number;
  readonly end: number;
  /** The symbol the marker named, which is what a heading keeps as its label. */
  readonly keep: string;
}

const RANGE = String.raw`L(\d+)(?:\s*-\s*L?(\d+))?`;

/** Form 1: a symbol in backticks, its lines, and the file it is in. */
const SYMBOL_IN_SOURCE = new RegExp(
  String.raw`\x60([^\x60\n]+)\x60\s*\(\s*${RANGE}\s*\)\s*in\s*\x60?<(code|document)_source:\s*([^>\n]+?)\s*>\x60?`,
  'g',
);
/** A symbol in backticks with lines and no file (headings carry this). */
const SYMBOL_WITH_RANGE = new RegExp(String.raw`\x60([^\x60\n]+)\x60\s*\(\s*${RANGE}\s*\)`, 'g');
/** Forms 2 and 4, optionally wrapped in backticks. */
const SOURCE_MARKER = /`?<(code|document)_source:\s*([^>\n]+?)\s*>`?/g;
const WIKI_PAGE_MARKER = /`?<wiki_page:\s*([^>#\s][^>#\n]*?)(?:#([^>\s]+))?\s*>`?/g;
/** A bare range, `(L24-L81)`, with no symbol before it. */
const BARE_RANGE = new RegExp(String.raw`\(\s*${RANGE}\s*\)`, 'g');
/** The `:L45-L120` a path can end with. */
const PATH_RANGE = /^(.*?):L?(\d+)(?:\s*-\s*L?(\d+))?$/;

/** A line range, with the end dropped when it is absent or not after the start. */
export function lineRange(
  start: string | undefined,
  end: string | undefined,
): { startLine?: number; endLine?: number } {
  if (start === undefined) return {};
  const startLine = Number(start);
  const endLine = end === undefined ? startLine : Number(end);
  return { startLine, endLine: endLine >= startLine ? endLine : startLine };
}

function normalisePath(path: string): string {
  return path.trim().replace(/^\.\//, '').replace(/^\/+/, '');
}

/** A `<code_source: …>` body: the path, and a range when the path ends with one. */
export function fileCitation(
  source: string,
  body: string,
  extra: { readonly symbol?: string; readonly startLine?: number; readonly endLine?: number } = {},
): WikiCitation {
  const kind = source === 'document' ? 'document' : 'code';
  const ranged = PATH_RANGE.exec(body.trim());
  const path = normalisePath(ranged?.[1] ?? body);
  const range = ranged ? lineRange(ranged[2], ranged[3]) : {};
  return { kind: 'file', source: kind, path, ...range, ...extra };
}

function overlaps(taken: readonly LocatedCitation[], start: number, end: number): boolean {
  return taken.some((other) => start < other.end && end > other.start);
}

type Reader = (match: RegExpExecArray) => { citation: WikiCitation | null; keep: string };

const READERS: readonly (readonly [RegExp, Reader])[] = [
  [
    SYMBOL_IN_SOURCE,
    (m) => ({
      citation: fileCitation(m[4] ?? 'code', m[5] ?? '', { symbol: (m[1] ?? '').trim(), ...lineRange(m[2], m[3]) }),
      keep: (m[1] ?? '').trim(),
    }),
  ],
  [SOURCE_MARKER, (m) => ({ citation: fileCitation(m[1] ?? 'code', m[2] ?? ''), keep: '' })],
  [
    WIKI_PAGE_MARKER,
    (m) => ({
      citation: { kind: 'wiki_page', page: (m[1] ?? '').trim(), ...(m[2] ? { slug: m[2] } : {}) },
      keep: '',
    }),
  ],
  [
    SYMBOL_WITH_RANGE,
    (m) => ({
      citation: { kind: 'file', source: 'code', path: '', symbol: (m[1] ?? '').trim(), ...lineRange(m[2], m[3]) },
      keep: (m[1] ?? '').trim(),
    }),
  ],
  [BARE_RANGE, (m) => ({ citation: { kind: 'file', source: 'code', path: '', ...lineRange(m[1], m[2]) }, keep: '' })],
];

/**
 * Every marker in `text`, in reading order. The forms are tried from the most
 * specific down and a later form never claims text an earlier one did, so
 * `` `Sym` (L1-L2) in `<code_source: a>` `` is ONE citation, not three.
 *
 * `inline: false` (body text) skips the two symbol-only forms: in a paragraph
 * `` `x` (L3) `` with no file is prose, and only a heading turns it into a
 * citation (issue 3983's heading rule).
 */
function locateCitations(text: string, options: { readonly inline?: boolean } = {}): LocatedCitation[] {
  const found: LocatedCitation[] = [];
  const readers = options.inline === true ? READERS : READERS.slice(0, 3);
  for (const [pattern, read] of readers) {
    pattern.lastIndex = 0;
    for (let match = pattern.exec(text); match !== null; match = pattern.exec(text)) {
      const start = match.index;
      const end = start + match[0].length;
      if (overlaps(found, start, end)) continue;
      const { citation, keep } = read(match);
      if (citation !== null) found.push({ citation, start, end, keep });
    }
  }
  return found.sort((a, b) => a.start - b.start);
}

/** The citations in a run of body text. */
export function parseCitations(text: string): WikiCitation[] {
  return locateCitations(text).map((located) => located.citation);
}

/**
 * A run of page markdown cut at its citation markers (issue 3986): the reader
 * renders each `citation` part as a chip and the `text` parts as they are, so
 * no marker reaches the screen as raw text and none silently disappears.
 */
export type WikiTextPart =
  | { readonly kind: 'text'; readonly text: string }
  | {
      readonly kind: 'citation';
      readonly citation: WikiCitation;
      /** The symbol the marker named (`Registry` of `` `Registry` (L24-L81) ``), shown before the chip; may be empty. */
      readonly keep: string;
    };

/**
 * `text` as parts. `inline: true` reads a heading, where a symbol with a bare
 * range is a citation too (see `locateCitations`).
 */
export function splitCitations(text: string, options: { readonly inline?: boolean } = {}): WikiTextPart[] {
  const parts: WikiTextPart[] = [];
  let cursor = 0;
  for (const item of locateCitations(text, options)) {
    if (item.start > cursor) parts.push({ kind: 'text', text: text.slice(cursor, item.start) });
    parts.push({ kind: 'citation', citation: item.citation, keep: item.keep });
    cursor = item.end;
  }
  if (cursor < text.length) parts.push({ kind: 'text', text: text.slice(cursor) });
  return parts;
}

/**
 * Markdown links `[text](url)` keep their text. Neither part holds a `[`: a
 * failed match then ends at the next one, and the time stays linear.
 */
const LINK = /\[([^[\]]*)\]\([^)[]*\)/g;

/**
 * A heading as a table of contents shows it, and the citations it carried.
 *
 * Line ranges, backticks and source markers are TOC noise (the owner's
 * decision: they are stripped in the UI as well as at the engine). What they
 * cited is not thrown away — it comes back as citations for the reader to show
 * as chips.
 */
export function cleanHeading(text: string): { label: string; citations: WikiCitation[] } {
  const located = locateCitations(text, { inline: true });
  let label = '';
  let cursor = 0;
  for (const item of located) {
    label += `${text.slice(cursor, item.start)}${item.keep}`;
    cursor = item.end;
  }
  label += text.slice(cursor);
  label = label.replace(LINK, '$1').replace(/`/g, '').replace(/\*\*|__/g, '').replace(/\s+/g, ' ');
  // "`Router` in <code_source …>" leaves a dangling "in": strip it only when a
  // marker was cut from the END, so "How to log in" keeps its last word.
  const last = located.at(-1);
  if (last !== undefined && text.slice(last.end).trim() === '') label = label.replace(/\s+(?:in|from)\s*$/i, '');
  label = label.replace(/[\s:–—-]+$/u, '').trim();
  return { label, citations: located.map((item) => item.citation) };
}
