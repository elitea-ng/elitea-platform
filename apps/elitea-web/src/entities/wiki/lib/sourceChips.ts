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
import { answerSourcesFromText, type AnswerSource, type AnswerSourceContext } from '@elitea/client-core/wiki';

import type { SourceChipModel } from '@/shared/ui/source-chip';
import { t } from '@/shared/i18n';

import { buildSourceLink } from './sourceLink';

/**
 * One source as a chip. The reading of the markers (labels, the tree page id,
 * the pinned code-host link) is `@elitea/client-core/wiki`'s
 * `answerSourcesFromText`, which mobile reads too (#4016); this adds the
 * words and the in-app link.
 */
function chipOf(source: AnswerSource): SourceChipModel {
  if (source.kind === 'wiki') {
    const hash = source.slug === undefined ? '' : `#${encodeURIComponent(source.slug)}`;
    return {
      id: source.id,
      kind: 'wiki',
      label: source.label,
      tooltip: source.page,
      ariaLabel: t('shared.sourceChip.aria', '{{kind}}: {{label}}', { kind: t('shared.sourceChip.wiki', 'Wiki page'), label: source.label }),
      ...(source.toolkitId === undefined
        ? {}
        : {
            href: `/deepwiki/${encodeURIComponent(source.toolkitId)}?page=${encodeURIComponent(source.page)}${hash}`,
            internal: true,
          }),
      data: { 'source-kind': 'wiki' },
    };
  }
  const kindWord = source.kind === 'document' ? t('shared.sourceChip.document', 'Document') : t('shared.sourceChip.code', 'Code');
  return {
    id: source.id,
    kind: source.kind,
    label: source.label,
    tooltip:
      source.href === undefined
        ? t('shared.sourceChip.noLink', '{{path}} (no link: the source commit is not known)', { path: source.path })
        : source.path,
    ariaLabel: t('shared.sourceChip.aria', '{{kind}}: {{label}}', { kind: kindWord, label: source.label }),
    ...(source.href === undefined ? {} : { href: source.href }),
    data: { 'source-kind': source.kind },
  };
}

/** The chips for the markers in `text`, repeated ones once, in reading order. */
export function sourceChipsFromText(text: string, context: AnswerSourceContext = {}): SourceChipModel[] {
  return answerSourcesFromText(text, context).map(chipOf);
}

/**
 * The slice's one source-link entry: a cited source's code-host link
 * (`build`, issue 3986) and an answer's marker chips (`chipsFromText`, issue
 * 3993). One export for both keeps the slice's public API curated.
 */
export const sourceLinks = { build: buildSourceLink, chipsFromText: sourceChipsFromText } as const;
