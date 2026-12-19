/**
 * Ported byte-for-byte from `EliteaUI/src/assets/search-icon.svg` (EliteaAI/EliteaUI `42e39404`,
 * git blob `652b9178`, the same as `svg/search-icon.svg` here).
 *
 * @public Icon surface: the set's glyph for the MUI icons it pairs with; their call sites move
 * to it in a later change, so this export exists ahead of its first consumer.
 *
 * Fixed size, 14×14 px from the SVG, not MUI's 1em box: `fontSize` and `sx` do not size it,
 * so the change that moves a call site to it sets the size there.
 *
 * `SearchIcon` is also the local name screens give the MUI icon it replaces
 * (`import SearchIcon from '@mui/icons-material/Search'`): the change that moves a call site
 * removes that import in the same edit.
 */
export { default as SearchIcon } from './svg/search-icon.svg?react';
