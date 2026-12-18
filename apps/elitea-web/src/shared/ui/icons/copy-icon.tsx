/**
 * Ported byte-for-byte from `EliteaUI/src/assets/copy.svg` (EliteaAI/EliteaUI `42e39404`,
 * git blob `fd1807ee`; `svg/copy-icon.svg` adds only the final newline
 * every file of this set ends with).
 *
 * @public Icon surface: the set's glyph for the MUI icons it pairs with; their call sites move
 * to it in a later change, so this export exists ahead of its first consumer.
 *
 * Fixed size, 16×16 px from the SVG, not MUI's 1em box: `fontSize` and `sx` do not size it,
 * so the change that moves a call site to it sets the size there.
 *
 * `CopyIcon` is also the local name screens give the MUI icon it replaces
 * (`import CopyIcon from '@mui/icons-material/ContentCopy'`): the change that moves a call site
 * removes that import in the same edit.
 * `widgets/support-assistant/vendor/components/icons/CopyIcon.tsx` is another
 * component of this name: import this one by its path.
 */
export { default as CopyIcon } from './svg/copy-icon.svg?react';
