import { focusRingSx } from '../focusRing';
import type { EliteaComponents } from '../theme-types';

/**
 * `MuiCssBaseline` (R-T12). Ported verbatim from `MainTheme.js:188-208`: the
 * app hides the native scrollbar chrome (every scroll surface that needs a
 * visible thumb uses `ScrollableContainer`'s SimpleBar instead) and disables
 * the text caret outside actual inputs.
 *
 * Focus (brand guide v3): ONE keyboard focus ring for every element, a 2px
 * ring in the scheme's signal colour (`focus.ring`: cyan on Ink, indigo on
 * Paper) with a 2px offset, so it stays visible on an indigo button in the
 * light scheme where signal equals primary. `:focus-visible` only: a mouse
 * click shows no ring. The values are in `../focusRing.ts`.
 *
 * Motion: a person who asks for less motion gets 0 for the three brand
 * durations, so a transition that reads `theme.vars.brandMotion.*` stops with
 * no code of its own. The selector is `:root:root` because MUI inserts its
 * `:root` variables after this sheet: a rule on `:root` loses to them
 * (`e2e/desktop/desktop.reduced-motion.spec.ts` holds this in a browser).
 * `easing` is a curve, not a time, and stays. The Branding page's preview has
 * its own variables (`--elp-*`) and no CssBaseline: the rule does not reach it.
 */
export const MuiCssBaseline: EliteaComponents['MuiCssBaseline'] = {
  styleOverrides: (theme) => ({
    '*': {
      scrollbarWidth: 'none',
    },
    ':focus-visible': focusRingSx(theme),
    '@media (prefers-reduced-motion: reduce)': {
      ':root:root': {
        [`--${theme.cssVarPrefix}-brandMotion-fast`]: '0s',
        [`--${theme.cssVarPrefix}-brandMotion-base`]: '0s',
        [`--${theme.cssVarPrefix}-brandMotion-handoff`]: '0s',
      },
    },
    body: {
      caretColor: 'transparent',
      height: '100%',
      '::-webkit-scrollbar': {
        display: 'none',
      },
      msOverflowStyle: 'none',
    },
    input: {
      caretColor: 'auto',
    },
    textarea: {
      caretColor: 'auto',
    },
  }),
};
