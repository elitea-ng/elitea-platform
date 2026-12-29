import type { EliteaComponents } from '../theme-types';
import { typeScale } from '../typeScale';

/**
 * `MuiFormLabel` (R-T12; typography spec §2). A form label is `labelMedium`,
 * whether it is a floating `InputLabel` or a bare `<FormLabel>` over a radio
 * group, toggle group or switch row.
 *
 * Without this key a bare `FormLabel` read MUI's `body1` alias
 * (`bodyMedium`, weight 400), so a radio-group label rendered lighter than
 * every TextField label beside it. `InputLabel` is a styled `FormLabel`, so
 * it gets this root too; `MuiInputLabel.ts` restates the same variant and
 * adds the shrink geometry.
 */
/*
 * A focused label takes the focus ring's colour (brand guide v3: `signal`),
 * not MUI's `primary.main`: dark Indigo is 2.69:1 on `elevated`, under AA for
 * text. An error label and its asterisk read `role.danger`, not MUI's
 * `error.main`: that red is a fill, 4.04:1 as text on the dark page.
 */
export const MuiFormLabel: EliteaComponents['MuiFormLabel'] = {
  styleOverrides: {
    root: ({ theme }) => ({
      ...typeScale(theme.typography.labelMedium),
      '&.Mui-focused:not(.Mui-error)': { color: theme.vars.palette.focus.ring },
      '&.Mui-error': { color: theme.vars.palette.role.danger },
    }),
    asterisk: ({ theme }) => ({
      '&.Mui-error': { color: theme.vars.palette.role.danger },
    }),
  },
};
