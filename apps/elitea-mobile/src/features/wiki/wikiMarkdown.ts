import { buildSourceLink, cleanHeading, createSlugger, splitCitations, wikiPageIdOf, type WikiCitation, type WikiManifest } from '@elitea/client-core/wiki';

/**
 * A wiki page's Markdown made ready for the app's Markdown renderer (#3994 L9).
 *
 * The engine writes citation markers into the text (`<code_source: path:L45-L120>`,
 * `` `Sym` (L1-L2) in `<code_source: …>` ``, `<document_source: …>`,
 * `<wiki_page: key#slug>`). Rendered as they are they read as raw tags, so each
 * becomes Markdown the renderer already draws safely, as the web reader turns
 * them into chips (`widgets/deepwiki/lib/citationMarkup.ts`):
 *
 * - a file the wiki's commit pins becomes a link to those lines on the code
 *   host (opened through the app's confirm-then-browser rule); without a
 *   commit it is inline code, never a link to the wrong lines;
 * - a wiki page becomes a `wikipage:` link the reader opens in the app.
 *
 * Fenced code is left alone (a `# From: <code_source: …>` line inside a block
 * is code), and a heading keeps its words only: what its markers cited follows
 * it as a line of its own, so the outline stays readable.
 */

/** The scheme of an in-app wiki page link: `wikipage:<page id>#<slug>` (letters only: the Markdown renderer reads a scheme as `[a-z]+:`). */
export const WIKI_PAGE_SCHEME = 'wikipage:';

export type CitationSource = Pick<WikiManifest, 'repository' | 'provider_type' | 'commit_hash'>;

const FENCE = /^\s{0,3}(`{3,}|~{3,})/;
const HEADING = /^(\s{0,3}#{1,6})\s+(.*)$/;

/** Text a Markdown link label or code span can carry unchanged. */
function escapeLabel(text: string): string {
  return text.replace(/([\\`*_[\]<>])/g, '\\$1');
}

/** `L45–120`, `L45`, or nothing. */
function rangeLabel(start: number | undefined, end: number | undefined): string {
  if (start === undefined) return '';
  return end !== undefined && end > start ? `L${String(start)}–${String(end)}` : `L${String(start)}`;
}

/** The in-app link of a cited wiki page. */
export function wikiPageLink(page: string, slug: string | undefined): string {
  return `${WIKI_PAGE_SCHEME}${encodeURIComponent(wikiPageIdOf(page))}${slug === undefined ? '' : `#${encodeURIComponent(slug)}`}`;
}

/** The page id and heading a `wikipage:` link names, or null for any other link. */
export function parseWikiPageLink(href: string): { page: string; slug: string | null } | null {
  if (!href.startsWith(WIKI_PAGE_SCHEME)) return null;
  const [rawPage = '', rawSlug] = href.slice(WIKI_PAGE_SCHEME.length).split('#', 2);
  try {
    const page = decodeURIComponent(rawPage);
    return page === '' ? null : { page, slug: rawSlug === undefined || rawSlug === '' ? null : decodeURIComponent(rawSlug) };
  } catch {
    return null;
  }
}

/** One citation as inline Markdown. */
export function citationMarkdown(citation: WikiCitation, wiki: CitationSource): string {
  if (citation.kind === 'wiki_page') {
    const label = wikiPageIdOf(citation.page).split('/').filter(Boolean).at(-1) ?? citation.page;
    return `[${escapeLabel(label.replace(/[-_]+/g, ' '))}](${wikiPageLink(citation.page, citation.slug)})`;
  }
  const range = rangeLabel(citation.startLine, citation.endLine);
  const label = citation.path === '' ? range : range === '' ? citation.path : `${citation.path} · ${range}`;
  if (label === '') return '';
  const href =
    citation.path === ''
      ? null
      : buildSourceLink({
          repository: wiki.repository,
          providerType: wiki.provider_type,
          commitHash: wiki.commit_hash,
          path: citation.path,
          startLine: citation.startLine,
          endLine: citation.endLine,
        });
  // A code span cannot hold a backtick: the rare path with one is shown without it.
  return href === null ? `\`${label.replace(/`/g, '')}\`` : `[${escapeLabel(label)}](${href})`;
}

function bodyLine(line: string, wiki: CitationSource): string {
  return splitCitations(line)
    .map((part) => (part.kind === 'text' ? part.text : `${part.keep === '' ? '' : `\`${part.keep.replace(/`/g, '')}\` `}${citationMarkdown(part.citation, wiki)}`))
    .join('');
}

function headingLines(marks: string, text: string, wiki: CitationSource): string[] {
  const { label, citations } = cleanHeading(text);
  const cited = citations.map((citation) => citationMarkdown(citation, wiki)).filter((chip) => chip !== '');
  return cited.length === 0 ? [`${marks} ${label}`] : [`${marks} ${label}`, '', cited.join(' · ')];
}

/** `markdown` with every citation marker outside code turned into a link or code span. */
export function wikiPageMarkdown(markdown: string, wiki: CitationSource): string {
  const out: string[] = [];
  let fence: string | null = null;
  for (const line of markdown.split('\n')) {
    const opener = FENCE.exec(line)?.[1];
    if (fence !== null) {
      out.push(line);
      if (opener !== undefined && opener[0] === fence[0] && opener.length >= fence.length) fence = null;
      continue;
    }
    if (opener !== undefined) {
      fence = opener;
      out.push(line);
      continue;
    }
    const heading = HEADING.exec(line);
    if (heading) out.push(...headingLines(heading[1] ?? '#', heading[2] ?? '', wiki));
    else out.push(bodyLine(line, wiki));
  }
  return out.join('\n');
}

/** One run of a page: a heading (its anchor) and what follows it up to the next heading. */
export interface WikiSection {
  /** The heading's `#slug` (web's slugger, so a shared link lands here); null for the text before the first heading. */
  slug: string | null;
  markdown: string;
}

/**
 * A ready page (`wikiPageMarkdown`) cut at its headings, outside fenced code,
 * so the reader knows where each heading sits and can scroll a `#slug` link
 * (a Sources chip of a section, #4016) to it. Slugs are assigned in one pass
 * per page: the second "Usage" is `usage-2`, as on web.
 */
export function wikiSections(markdown: string): WikiSection[] {
  const slug = createSlugger();
  const sections: WikiSection[] = [];
  let current: { slug: string | null; lines: string[] } = { slug: null, lines: [] };
  let fence: string | null = null;
  for (const line of markdown.split('\n')) {
    const opener = FENCE.exec(line)?.[1];
    if (fence !== null) {
      if (opener !== undefined && opener[0] === fence[0] && opener.length >= fence.length) fence = null;
    } else if (opener !== undefined) {
      fence = opener;
    } else {
      const heading = HEADING.exec(line);
      if (heading) {
        if (current.slug !== null || current.lines.some((l) => l.trim() !== '')) sections.push({ slug: current.slug, markdown: current.lines.join('\n') });
        current = { slug: slug((heading[2] ?? '').trim()), lines: [] };
      }
    }
    current.lines.push(line);
  }
  if (current.slug !== null || current.lines.some((l) => l.trim() !== '')) sections.push({ slug: current.slug, markdown: current.lines.join('\n') });
  return sections;
}
