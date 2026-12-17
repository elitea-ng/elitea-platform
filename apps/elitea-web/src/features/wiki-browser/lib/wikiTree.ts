/**
 * Moved to `@elitea/client-core/wiki` (libs/ts/client-core/src/wiki) so the
 * mobile reader (#3994 L9, #4016) reads wikis by the same rules; this file
 * keeps the slice's import path and its tests.
 */
export {
  buildWikiTree,
  titleFromSlug,
  type WikiTree,
  type WikiTreePage,
  type WikiTreeSection,
} from '@elitea/client-core/wiki';
