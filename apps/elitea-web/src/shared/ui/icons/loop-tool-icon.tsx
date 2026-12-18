/**
 * Ported byte-for-byte from `EliteaUI/src/assets/loop_tool.svg` (EliteaAI/EliteaUI `42e39404`,
 * git blob `994dcbd5`, the same as `svg/loop-tool-icon.svg` here).
 *
 * @public Icon surface: the set's glyph for the MUI icons it pairs with; their call sites move
 * to it in a later change, so this export exists ahead of its first consumer.
 *
 * Fixed size, 16×16 px from the SVG, not MUI's 1em box: `fontSize` and `sx` do not size it,
 * so the change that moves a call site to it sets the size there.
 */
export { default as LoopToolIcon } from './svg/loop-tool-icon.svg?react';
