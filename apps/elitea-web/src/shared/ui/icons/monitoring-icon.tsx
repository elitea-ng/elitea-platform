/**
 * Ported from `EliteaUI/src/assets/monitoring.svg` (EliteaAI/EliteaUI `42e39404`).
 *
 * The source fills the path with the literal `#A9B7C1`; here it is `currentColor`, as R-T8
 * asks of every icon in this set. `#A9B7C1` is the dark scheme's `text.default`, so next to
 * default text in dark the glyph looks as before; in light it now follows the text colour.
 *
 * @public Icon surface: the set's glyph for the MUI icons it pairs with; their call sites move
 * to it in a later change, so this export exists ahead of its first consumer.
 */
export { default as MonitoringIcon } from './svg/monitoring-icon.svg?react';
