/**
 * Public API — spec §3.3: named exports only, curated (§3.5 budget: ≤20).
 *
 * The wiki search (issue 3988): the palette, the ⌘K chord that opens it, and
 * the page shape the workspace hands it. The index, its worker and the rows'
 * keyboard are internal.
 */
export type { SearchPage } from './lib/pageSections';
// The reader marks searched words with the search's own matcher (issue 3988).
export { hitSpans } from './lib/snippet';
export { useSearchShortcut } from './model/useSearchShortcut';
export { WikiSearchPalette, type WikiSearchTarget } from './ui/WikiSearchPalette';
