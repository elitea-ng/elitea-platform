/**
 * Ported byte-for-byte from `EliteaUI/src/assets/download.svg` (EliteaAI/EliteaUI `42e39404`,
 * git blob `e62ea987`; `svg/download-icon.svg` adds only the final newline
 * every file of this set ends with).
 *
 * @public Icon surface: the set's glyph for the MUI icons it pairs with; their call sites move
 * to it in a later change, so this export exists ahead of its first consumer.
 *
 * Fixed size, 16×16 px from the SVG, not MUI's 1em box: `fontSize` and `sx` do not size it,
 * so the change that moves a call site to it sets the size there.
 *
 * `DownloadIcon` is also the local name screens give the MUI icon it replaces
 * (`import DownloadIcon from '@mui/icons-material/FileDownload'`): the change that moves a call
 * site removes that import in the same edit.
 */
export { default as DownloadIcon } from './svg/download-icon.svg?react';
