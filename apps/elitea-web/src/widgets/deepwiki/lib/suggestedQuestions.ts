/**
 * The questions the engine wrote for a page (issue 3994 L5), read from the
 * open version's manifest (`pages[].suggested_questions`). They replace
 * questions guessed from the page's H2 headings: the engine wrote them from
 * what the planner asked the page to cover.
 *
 * The one reader for every chat surface: the drawer's empty state uses it,
 * and the chat panel's "Ask about this page" (issue 3990) can take it in place
 * of its heading templates. A manifest that lists keys only (schema 1 and 2),
 * a page without questions, or no page gives none.
 */
import type { WikiManifest } from '@/entities/wiki';

/** At most this many are offered. */
const MAX_SUGGESTED_QUESTIONS = 3;

export function pageSuggestedQuestions(
  manifest: WikiManifest | undefined,
  pageKey: string | null | undefined,
): string[] {
  if (manifest === undefined || !pageKey) return [];
  for (const entry of manifest.pages ?? []) {
    if (typeof entry === 'string' || entry.key !== pageKey) continue;
    return (entry.suggested_questions ?? [])
      .filter((question) => typeof question === 'string' && question.trim() !== '')
      .slice(0, MAX_SUGGESTED_QUESTIONS);
  }
  return [];
}
