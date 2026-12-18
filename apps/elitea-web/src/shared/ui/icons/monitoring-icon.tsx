/**
 * Ported from `EliteaUI/src/assets/monitoring.svg` (EliteaAI/EliteaUI `42e39404`, git blob
 * `62321534`), with one change.
 *
 * The source fills the path with the literal `#A9B7C1`; here it is `currentColor`, the set's usual
 * convention (R-T8; a few icons such as `context-icon.tsx` keep a literal fill on purpose): the
 * glyph takes the colour of the text around it instead of a fixed grey.
 *
 * @public Icon surface: the set's glyph for the MUI icons it pairs with; their call sites move
 * to it in a later change, so this export exists ahead of its first consumer.
 *
 * Fixed size, 16×16 px from the SVG, not MUI's 1em box: `fontSize` and `sx` do not size it,
 * so the change that moves a call site to it sets the size there.
 */
export { default as MonitoringIcon } from './svg/monitoring-icon.svg?react';
