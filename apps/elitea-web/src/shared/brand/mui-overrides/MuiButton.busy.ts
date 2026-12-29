import type { EliteaComponents } from '../theme-types';

/**
 * A disabled button with a progress ring in it is a button that works. Two
 * kinds of call sites draw it: `loading`, and a `CircularProgress` in a
 * button that the call site disables.
 */
const BUSY = '&.Mui-disabled:has(.MuiCircularProgress-root)';
const RING = '& .MuiCircularProgress-root';
const CENTRE = '&.Mui-disabled.MuiButton-loading.MuiButton-loadingPositionCenter';

/**
 * `MuiButton` entries for the progress ring and for a button while it works.
 *
 * - Each button: the ring is `role.primaryText`, the brand colour as a thin
 *   line. The label of a disabled button is faint on purpose, but the ring
 *   says that work goes on, so it stays strong.
 * - A filled button keeps its fill and its label, and the ring has the colour
 *   of the label. On the grey disabled fill a ring in the brand colour does
 *   not show (1.1:1 on dark). A disabled button with no ring stays grey.
 * - A ring in the centre (`loadingPosition="center"`, the default of MUI's
 *   `Button`) replaces the label and its icons. MUI hides that label, but the
 *   `:disabled` colour of each variant shows it again, below the ring, and an
 *   icon with a colour of its own stays.
 * - `text` with `color="inherit"` stands on a filled alert, where the brand
 *   colour cannot be read: its label and its ring keep the colour of the alert.
 *
 * The ring names the role of the label and not `currentColor`, because a
 * label below a ring in the centre is transparent.
 *
 * Entries and not `styleOverrides.root`: the desktop theme has its own root
 * and keeps the entries. The first one is for each variant, so it must stay
 * before the others. Its own file for `MuiButton.ts`'s `max-lines` budget,
 * like `MuiButton.builtIn.ts`: still the one `MuiButton` key of R-T12.
 */
export const MuiButtonBusyVariants: NonNullable<NonNullable<EliteaComponents['MuiButton']>['variants']> = [
  {
    props: {},
    style: ({ theme }) => ({
      [RING]: { color: theme.vars.palette.role.primaryText },
      [CENTRE]: {
        color: 'transparent',
        '& .MuiButton-startIcon, & .MuiButton-endIcon': { visibility: 'hidden' },
      },
    }),
  },
  {
    props: { variant: 'contained' },
    style: ({ theme }) => ({
      [BUSY]: { backgroundColor: theme.vars.palette.background.button.primary.default, color: theme.vars.palette.role.onPrimary },
      [RING]: { color: theme.vars.palette.role.onPrimary },
    }),
  },
  {
    props: { variant: 'elitea', color: 'primary' },
    style: ({ theme }) => ({
      [BUSY]: { backgroundColor: theme.vars.palette.background.button.primary.default, color: theme.vars.palette.role.onPrimary },
      [RING]: { color: theme.vars.palette.role.onPrimary },
    }),
  },
  {
    props: { variant: 'special' },
    style: ({ theme }) => ({
      [BUSY]: { backgroundColor: theme.vars.palette.background.button.special.default, color: theme.vars.palette.text.button.specialDefault },
      [RING]: { color: theme.vars.palette.text.button.specialDefault },
    }),
  },
  {
    props: { variant: 'maxi' },
    style: ({ theme }) => ({
      [BUSY]: { backgroundColor: theme.vars.palette.background.button.maxi.default, color: theme.vars.palette.role.onPrimary },
      [RING]: { color: theme.vars.palette.role.onPrimary },
    }),
  },
  {
    props: { variant: 'neutral' },
    style: ({ theme }) => ({
      [BUSY]: {
        backgroundColor: theme.vars.palette.background.button.neutral.default,
        color: theme.vars.palette.role.onPrimary,
        '& .MuiButton-startIcon': { color: theme.vars.palette.role.onPrimary },
      },
      [RING]: { color: theme.vars.palette.role.onPrimary },
    }),
  },
  {
    props: { variant: 'positive' },
    style: ({ theme }) => ({
      [BUSY]: {
        backgroundColor: theme.vars.palette.background.button.positive.default,
        color: theme.vars.palette.role.onPrimary,
        '& .MuiButton-startIcon': { color: theme.vars.palette.role.onPrimary },
      },
      [RING]: { color: theme.vars.palette.role.onPrimary },
    }),
  },
  {
    props: { variant: 'alarm' },
    style: ({ theme }) => ({
      [BUSY]: { backgroundColor: theme.vars.palette.background.button.alarm.default, color: theme.vars.palette.text.button.primary },
      [RING]: { color: theme.vars.palette.text.button.primary },
    }),
  },
  {
    props: { variant: 'elitea', color: 'alarm' },
    style: ({ theme }) => ({
      [BUSY]: { backgroundColor: theme.vars.palette.background.button.alarm.default, color: theme.vars.palette.text.button.primary },
      [RING]: { color: theme.vars.palette.text.button.primary },
    }),
  },
  {
    props: { variant: 'text', color: 'inherit' },
    style: {
      [BUSY]: { color: 'inherit' },
      [RING]: { color: 'inherit' },
      // No role names the colour of the alert, so here the text is transparent and not the colour that the ring takes.
      [CENTRE]: {
        color: 'inherit',
        WebkitTextFillColor: 'transparent',
        '& > svg': { visibility: 'hidden' },
        '& .MuiButton-loadingIndicator': { color: 'inherit' },
      },
    },
  },
];
