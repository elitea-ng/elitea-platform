import type { EliteaOverrideTheme } from './theme-types';

/**
 * The one keyboard focus ring (brand guide v3): 2px in the scheme's signal
 * colour (`focus.ring`) with a 2px offset. The common `:focus-visible` rule in
 * `mui-overrides/MuiCssBaseline.ts` reads it, so most elements need nothing.
 *
 * A module of its own, as `typeScale.ts` is: lazy chunks that draw a ring do
 * not pull the theme builder in.
 *
 * Use it where a component draws the ring itself:
 *  - a card that shows the ring of its own button:
 *    `'&:has([data-card-open]:focus-visible)': focusRingSx(theme)`;
 *  - a row that clips its outside edge:
 *    `'&:focus-visible': focusRingSx(theme, { inset: true })`.
 */
export function focusRingSx(theme: Pick<EliteaOverrideTheme, 'vars'>, { inset = false }: { readonly inset?: boolean } = {}) {
  return {
    outline: `2px solid ${theme.vars.palette.focus.ring}`,
    outlineOffset: inset ? '-2px' : '2px',
  };
}
