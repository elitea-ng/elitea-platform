/**
 * Citation chips for the wiki reader (issue 3986): the label and the link of
 * a cited source, and a page's text with every marker turned into a chip.
 *
 * A CHIP LINKS TO THE CODE HOST AT THE WIKI'S COMMIT (the owner's decision; an
 * in-app code preview is a later story). The link is `buildSourceLink`'s,
 * pinned to `commit_hash`; when it cannot build one — no commit, an unknown
 * provider, no path — the chip is plain text. Never a link to the wrong lines.
 *
 * IN TEXT, A CHIP IS SANITISED HTML. Page text renders through
 * `shared/ui/Markdown`, whose leaves are HTML strings, so a chip inside a
 * paragraph, a list item, a table cell or a heading is a `<cite>` (inside an
 * `<a>` when it links) written into the markdown. Every value in it is escaped
 * here, and the HTML still passes the one sanitiser (`sanitizeMarkdownHtml`)
 * on its way to the screen. That sanitiser drops `class` and `data-*`, so the
 * chip is told apart by its element: `<cite>` is what a citation is, and the
 * reader's `sx` styles it.
 */
import { buildSourceLink, type parseWikiDocument, type WikiManifest } from '@/entities/wiki';
import { t } from '@/shared/i18n';

type WikiDocument = ReturnType<typeof parseWikiDocument>;
export type WikiCitation = WikiDocument['citations'][number];
type TextPart = Extract<WikiDocument['blocks'][number], { kind: 'text' }>['parts'][number];

/** The manifest fields a link needs. */
export type CitationSource = Pick<WikiManifest, 'repository' | 'provider_type' | 'commit_hash'>;

/** `L45–120`, `L45`, or nothing. */
export function rangeLabel(start: number | undefined, end: number | undefined): string {
  if (start === undefined) return '';
  return end !== undefined && end > start ? `L${String(start)}–${String(end)}` : `L${String(start)}`;
}

/** What a chip says: `path · L45–120`, a bare range for a heading, or the wiki page. */
export function citationLabel(citation: WikiCitation): string {
  if (citation.kind === 'wiki_page') return citation.page;
  const range = rangeLabel(citation.startLine, citation.endLine);
  if (citation.path === '') return range;
  return range === '' ? citation.path : `${citation.path} · ${range}`;
}

/** The code host URL of a file citation at the wiki's commit, or null. */
export function citationHref(citation: WikiCitation, wiki: CitationSource): string | null {
  if (citation.kind !== 'file' || citation.path === '') return null;
  return buildSourceLink({
    repository: wiki.repository,
    providerType: wiki.provider_type,
    commitHash: wiki.commit_hash,
    path: citation.path,
    startLine: citation.startLine,
    endLine: citation.endLine,
  });
}

const HTML_ESCAPES: Readonly<Record<string, string>> = {
  '&': '&amp;',
  '<': '&lt;',
  '>': '&gt;',
  '"': '&quot;',
  "'": '&#x27;',
  // Markdown would read these inside the chip's text as emphasis or code.
  '*': '&#x2A;',
  _: '&#x5F;',
  '`': '&#x60;',
  '[': '&#x5B;',
  ']': '&#x5D;',
  '\\': '&#x5C;',
  '~': '&#x7E;',
  '|': '&#x7C;',
};

function escapeHtml(value: string): string {
  return value.replace(/[&<>"'*_`[\]\\~|]/g, (char) => HTML_ESCAPES[char] ?? char);
}

/** The deep link of a `<wiki_page: …>` citation, on this route. */
function wikiPageHref(citation: Extract<WikiCitation, { kind: 'wiki_page' }>): string {
  const slug = citation.slug === undefined ? '' : `#${encodeURIComponent(citation.slug)}`;
  return `?page=${encodeURIComponent(citation.page)}${slug}`;
}

/** One chip as HTML. */
export function citationHtml(citation: WikiCitation, wiki: CitationSource): string {
  const label = escapeHtml(citationLabel(citation));
  if (citation.kind === 'wiki_page') {
    // Same tab: the reader opens it in place (`WikiReaderFrame`).
    return `<a href="${escapeHtml(wikiPageHref(citation))}"><cite>${label}</cite></a>`;
  }
  const href = citationHref(citation, wiki);
  if (href === null) return `<cite title="${label}">${label}</cite>`;
  const title = escapeHtml(t('deepwiki.citation.open', 'Open {{source}} on the code host', { source: citationLabel(citation) }));
  return `<a href="${escapeHtml(href)}" target="_blank" rel="noopener noreferrer" title="${title}"><cite>${label} ↗</cite></a>`;
}

/** The page a chip's `?page=…#slug` link names, or null for any other link. */
export function wikiPageOfHref(href: string): { page: string; slug: string | null } | null {
  if (!href.startsWith('?page=')) return null;
  const url = new URL(href, 'https://wiki.invalid/');
  const page = url.searchParams.get('page') ?? '';
  const slug = decodeURIComponent(url.hash.replace(/^#/, ''));
  return page === '' ? null : { page, slug: slug === '' ? null : slug };
}

/** A text block's markdown with every marker as a chip; a cited symbol stays, as code, before its chip. */
export function partsToMarkdown(parts: readonly TextPart[], wiki: CitationSource): string {
  return parts
    .map((part) => {
      if (part.kind === 'text') return part.text;
      const chip = citationHtml(part.citation, wiki);
      const symbol = part.keep.replace(/`/g, '');
      return symbol === '' ? chip : `\`${symbol}\` ${chip}`;
    })
    .join('');
}
