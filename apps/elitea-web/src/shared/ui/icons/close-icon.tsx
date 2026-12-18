/**
 * Ported byte-for-byte from `EliteaUI/src/assets/close-icon.svg` (EliteaAI/EliteaUI `42e39404`,
 * git blob `d55c3bcb`, the same as `svg/close-icon.svg` here).
 *
 * @public Icon surface: the set's glyph for the MUI icons it pairs with; their call sites move
 * to it in a later change, so this export exists ahead of its first consumer.
 *
 * Fixed size, 12×12 px from the SVG, not MUI's 1em box: `fontSize` and `sx` do not size it,
 * so the change that moves a call site to it sets the size there.
 *
 * `CloseIcon` is also the local name screens give the MUI icon it replaces
 * (`import CloseIcon from '@mui/icons-material/Close'`): the change that moves a call site
 * removes that import in the same edit.
 */
export { default as CloseIcon } from './svg/close-icon.svg?react';
