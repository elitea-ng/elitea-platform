/**
 * The fork glyph: one path that splits in two, drawn from the path of the MUI `CallSplit` icon
 * (24-unit box, `currentColor`), so the screen looks as it did with that icon and the change of
 * the drawing is made in one place (ADR-0062, Amendment 4, item 4). It has no drawing in the
 * legacy app.
 *
 * Fixed size, 16×16 px from the SVG, not MUI's 1em box: `fontSize` and `sx` do not size it, so
 * the call site sets the size.
 */
export { default as ForkIcon } from './svg/fork-icon.svg?react';
