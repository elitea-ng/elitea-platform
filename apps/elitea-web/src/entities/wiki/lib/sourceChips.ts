/**
 * The chips an answer's source markers become (issue 3993): ONE entry point
 * for normal chat, the wiki chat and Inventory Ask, over the three marker
 * kinds `<code_source: path:L45-L120>` (and the range-less form),
 * `<document_source: …>` and `<wiki_page: key#slug>`.
 *
 * A marker this parser does not read stays in the text; it never becomes a
 * chip. A code or document chip links to the code host only when
 * `buildSourceLink` can pin it to a commit; without one it is a label, never a
 * link to the wrong lines. A wiki chip without a toolkit id is a label too.
 */
import type { SourceChipModel } from '@/shared/ui/source-chip';
import { t } from '@/shared/i18n';

import { parseCitations, type WikiCitation } from './wikiCitations';
import { buildSourceLink } from './sourceLink';

/** What the surface knows about where the cited wiki or repository lives. */
interface SourceChipContext {
  /** The DeepWiki toolkit the answer came from; wiki chips link to it. */
  readonly toolkitId?: string | number | null | undefined;
  readonly repository?: string | null | undefined;
  readonly providerType?: string | null | undefined;
  readonly commitHash?: string | null | undefined;
}

const words = (text: string): string => text.replace(/[-_]+/g, ' ').trim();

/**
 * The tree's page id (`architecture/router`) a marker's page key names. The
 * engine may cite the object key (`{wiki}/wiki_pages/architecture/router.md`,
 * a manifest v3 version's `{wiki}/versions/{id}/wiki_pages/…`, or
 * `wiki_pages/…`); a deep link takes the tree id, which is the path under
 * `wiki_pages/` without `.md` (`features/wiki-browser` wikiTree), and the
 * wiki opens it in the version being read.
 */
function wikiPageId(key: string): string {
  const marker = key.lastIndexOf('wiki_pages/');
  const relative = marker >= 0 ? key.slice(marker + 'wiki_pages/'.length) : key;
  return relative.replace(/\.md$/i, '');
}

/** `architecture/router-core` is shown as `router core`: the page's own name, not its folder. */
function pageName(page: string): string {
  return words(page.split('/').filter(Boolean).at(-1) ?? page);
}

function wikiChip(citation: Extract<WikiCitation, { kind: 'wiki_page' }>, context: SourceChipContext): SourceChipModel {
  const page = wikiPageId(citation.page);
  const label = citation.slug === undefined ? pageName(page) : `${pageName(page)} › ${words(citation.slug)}`;
  const toolkit = String(context.toolkitId ?? '').trim();
  const hash = citation.slug === undefined ? '' : `#${encodeURIComponent(citation.slug)}`;
  return {
    id: `wiki:${page}#${citation.slug ?? ''}`,
    kind: 'wiki',
    label,
    tooltip: page,
    ariaLabel: t('shared.sourceChip.aria', '{{kind}}: {{label}}', { kind: t('shared.sourceChip.wiki', 'Wiki page'), label }),
    ...(toolkit === ''
      ? {}
      : {
          href: `/deepwiki/${encodeURIComponent(toolkit)}?page=${encodeURIComponent(page)}${hash}`,
          internal: true,
        }),
    data: { 'source-kind': 'wiki' },
  };
}

function fileChip(citation: Extract<WikiCitation, { kind: 'file' }>, context: SourceChipContext): SourceChipModel | null {
  if (citation.path === '') return null;
  const { startLine, endLine } = citation;
  const lines =
    startLine === undefined ? '' : ` · L${String(startLine)}${endLine === undefined || endLine === startLine ? '' : `–${String(endLine)}`}`;
  const label = `${citation.path}${lines}`;
  const href = buildSourceLink({
    repository: context.repository,
    providerType: context.providerType,
    commitHash: context.commitHash,
    path: citation.path,
    startLine,
    endLine,
  });
  const kindWord =
    citation.source === 'document' ? t('shared.sourceChip.document', 'Document') : t('shared.sourceChip.code', 'Code');
  return {
    id: `${citation.source}:${label}`,
    kind: citation.source,
    label,
    tooltip: href === null ? t('shared.sourceChip.noLink', '{{path}} (no link: the source commit is not known)', { path: citation.path }) : citation.path,
    ariaLabel: t('shared.sourceChip.aria', '{{kind}}: {{label}}', { kind: kindWord, label }),
    ...(href === null ? {} : { href }),
    data: { 'source-kind': citation.source },
  };
}

/** The chips for the markers in `text`, repeated ones once, in reading order. */
export function sourceChipsFromText(text: string, context: SourceChipContext = {}): SourceChipModel[] {
  const seen = new Set<string>();
  const chips: SourceChipModel[] = [];
  for (const citation of parseCitations(text)) {
    const chip = citation.kind === 'wiki_page' ? wikiChip(citation, context) : fileChip(citation, context);
    if (chip === null || seen.has(chip.id)) continue;
    seen.add(chip.id);
    chips.push(chip);
  }
  return chips;
}

/**
 * The slice's one source-link entry: a cited source's code-host link
 * (`build`, issue 3986) and an answer's marker chips (`chipsFromText`, issue
 * 3993). One export for both keeps the slice's public API curated.
 */
export const sourceLinks = { build: buildSourceLink, chipsFromText: sourceChipsFromText } as const;
