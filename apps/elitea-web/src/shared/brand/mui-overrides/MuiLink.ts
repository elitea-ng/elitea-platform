import type { EliteaComponents } from '../theme-types';

/**
 * `MuiLink` (R-T12). Not one of the baseline's keys. MUI paints a link in `primary.main`, which is a fill
 * colour: on a dark surface it has 3.1:1, under the 4.5:1 of text. `role.primaryText` is the brand colour as
 * text, with at least 4.5:1 in both schemes also for a brand that states only a hue, so a link in the
 * default colour reads on the page and on a card (MuiLink.contrast.test.ts). An alert's own background is not
 * computed there.
 *
 * A link with `color="error"` takes its label from `MuiTypography.ts`. Its line is stated here, so that the
 * line and the label are one red.
 */
export const MuiLink: EliteaComponents['MuiLink'] = {
  variants: [
    {
      props: { color: 'primary' },
      style: ({ theme }) => ({
        color: theme.vars.palette.role.primaryText,
        textDecorationColor: theme.vars.palette.role.primaryText,
      }),
    },
    {
      props: { color: 'error' },
      style: ({ theme }) => ({ textDecorationColor: theme.vars.palette.role.danger }),
    },
  ],
};
