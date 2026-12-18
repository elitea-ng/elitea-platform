/**
 * What a wiki chat question is about (issue 3990): the whole wiki, one page, or
 * one section of a page. The composer shows it as a chip; removing the chip
 * goes back to the whole wiki.
 *
 * NO ENGINE WORK. The whole wiki is a question with no attachment: the engine
 * searches and reads the wiki's own sections (`search_wiki`,
 * `read_wiki_page`, #3991). A page is the existing `context_paths` attachment,
 * resolved server-side against the open version's manifest under its 32k
 * budget. A section is that page, plus the section's own text as an
 * `extra_context` file, so the answer starts from the part the reader asked
 * about.
 */
import { t } from '@/shared/i18n';

/** The engine's own limits on `extra_context` (run/extracontext.go). */
const MAX_EXTRA_FILES = 5;
const EXTRA_FILE_BUDGET = 6000;

export type WikiChatScope =
  | { readonly kind: 'wiki' }
  | {
      readonly kind: 'page';
      /** The manifest entry, as the context picker attaches it. */
      readonly pageKey: string;
      readonly page: string;
    }
  | {
      readonly kind: 'section';
      readonly pageKey: string;
      readonly page: string;
      readonly slug: string;
      readonly section: string;
      /** The section's text, sent with the question. */
      readonly text: string;
    };

export const WHOLE_WIKI: WikiChatScope = { kind: 'wiki' };

/** The chip's label: `Whole wiki`, `This page`, or `This page › Section`. */
export function scopeLabel(scope: WikiChatScope): string {
  if (scope.kind === 'wiki') return t('widgets.deepwiki.chat.scopeWiki', 'Whole wiki');
  const page = t('widgets.deepwiki.chat.scopePage', 'This page');
  return scope.kind === 'page' ? page : `${page} › ${scope.section}`;
}

/** The chip's tooltip: which page and section, by name. */
export function scopeTitle(scope: WikiChatScope): string {
  if (scope.kind === 'wiki') {
    return t('widgets.deepwiki.chat.scopeWikiHint', 'The answer searches every page of this wiki.');
  }
  return scope.kind === 'page' ? scope.page : `${scope.page} › ${scope.section}`;
}

interface Attachment {
  readonly name: string;
  readonly content: string;
}

/**
 * The next question's attachments with the scope folded in: the scope's page
 * first among the attached pages (once), and a section's text first among
 * the attached files while a slot is free.
 */
export function scopedAttachments<A extends Attachment>(
  scope: WikiChatScope,
  contextPaths: readonly string[],
  attachments: readonly A[],
): { readonly contextPaths: readonly string[]; readonly attachments: readonly Attachment[] } {
  if (scope.kind === 'wiki') return { contextPaths, attachments };
  const paths = [scope.pageKey, ...contextPaths.filter((path) => path !== scope.pageKey)];
  if (scope.kind === 'page') return { contextPaths: paths, attachments };
  // The reader's own files come first in priority: with every slot taken
  // (the host refuses more than five), the section text is left out rather
  // than one of theirs, and the page itself still goes in `context_paths`.
  if (attachments.length >= MAX_EXTRA_FILES) return { contextPaths: paths, attachments };
  const section: Attachment = {
    name: `${scope.page} › ${scope.section}`,
    // Code points, as the host counts its budget (`[]rune`), not UTF-16 units.
    content: Array.from(scope.text).slice(0, EXTRA_FILE_BUDGET).join(''),
  };
  return { contextPaths: paths, attachments: [section, ...attachments] };
}

/** The question a suggestion or a heading's Ask starts with. */
export function explainQuestion(heading: string): string {
  return t('widgets.deepwiki.chat.explain', 'Explain {{heading}}', { heading });
}
