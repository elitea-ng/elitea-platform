import type { EliteaComponents } from '../theme-types';

/**
 * `MuiButton` entries for the looks that MUI brings itself and the baseline
 * never had: `outlined`, and `text` with `color="inherit"`. Without an entry
 * the colour came from MUI or from the plain `text` entry, and the label was
 * under 4.5:1.
 *
 * - `text` + `inherit`: the plain `text` entry sets `text.default` for every
 *   `color`, so the button did not take the colour of the alert it stands in
 *   (1.9:1 on the filled error alert, dark). The hover fill is `role.hover`:
 *   the stronger `background.button.secondary.default` gives 4.48:1 there.
 *   That fill is faint on a filled alert, so the label also gets an underline.
 * - `outlined` + `primary`: MUI paints the label in `primary.main`. Indigo is
 *   a fill, not a text colour, on a dark surface (3.1:1). The label is
 *   `role.primaryText`, the brand colour as text (4.5:1 or more in both
 *   schemes, also for a client brand that states only a hue), and the edge
 *   `role.borderStrong` (brand guide v3, WCAG 1.4.11).
 * - `outlined` + `error`: `error.main` is the red of a fill (3.9:1 as text,
 *   dark). `role.danger` is the red of a text.
 *
 * The two `outlined` entries have no focus rule and no hover edge: such a rule
 * would win over the edge that a call site sets in `sx` (`FullAutoControls.tsx`,
 * white on the red banner).
 *
 * `outlined` with `secondary`, `warning` or `inherit` passes as MUI paints it.
 *
 * Its own file for `MuiButton.ts`'s `max-lines` budget, like
 * `MuiButton.root.ts`: still the one `MuiButton` key of R-T12. `MuiButton.ts`
 * spreads it last, because `text` + `inherit` must win over plain `text`.
 */
export const MuiButtonBuiltInVariants: NonNullable<NonNullable<EliteaComponents['MuiButton']>['variants']> = [
  {
    props: { variant: 'text', color: 'inherit' },
    style: ({ theme }) => ({
      color: 'inherit',
      '&:hover, &:focus-visible': { backgroundColor: theme.vars.palette.role.hover },
      '&:hover': { textDecoration: 'underline' },
      // The plain `text` entry adds a `border.lines` edge when pressed: a grey line on a red alert.
      '&:active': { backgroundColor: theme.vars.palette.role.hover, color: 'inherit', border: 'none' },
    }),
  },
  {
    props: { variant: 'outlined', color: 'primary' },
    style: ({ theme }) => ({
      color: theme.vars.palette.role.primaryText,
      borderColor: theme.vars.palette.role.borderStrong,
      '&:hover': { backgroundColor: theme.vars.palette.background.button.secondary.default },
    }),
  },
  {
    props: { variant: 'outlined', color: 'error' },
    style: ({ theme }) => ({
      color: theme.vars.palette.role.danger,
      borderColor: theme.vars.palette.role.danger,
      '&:hover': { backgroundColor: theme.vars.palette.background.button.secondary.default },
    }),
  },
];
