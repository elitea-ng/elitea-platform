import type { EliteaComponents } from '../theme-types';
import { typeScale } from '../typeScale';

/**
 * `MuiChip` — canonical elitea-ui shape (`MainTheme.js:217-227`), token-wired.
 *
 * Unit T2 §3 classified admin-ui's chip as class (b): it branches on the
 * palette mode in JavaScript (an R-T2 violation) and adds a transparent
 * `outlined` rework plus a `deleteIcon` override. None of that is
 * ported — the branch is precisely what the CSS-variable layer exists to
 * delete, and the canonical two-slot override below is scheme-correct by
 * construction.
 */
export const MuiChip: EliteaComponents['MuiChip'] = {
  styleOverrides: {
    root: ({ theme }) => ({
      background: theme.vars.palette.background.avatar,
      // MEASURED, reference source: `apps/elitea-ui/src/MainTheme.js:144-155`
      // sets `background` and `outlined` and NO `borderRadius`, so every chip
      // in the baseline renders MUI's own default — `borderRadius: 32 / 2`,
      // that is 16px. `shape.radiusLg` is 16 (`tokens/default.pack.json:23`),
      // so this states the same number as a token instead of inheriting a
      // library constant that a MUI upgrade can move.
      //
      // It goes on `root` and not on a state slot. `.Mui-selected`/
      // `.MuiChip-clickable` carry no radius of their own, so no `&&`
      // specificity lift is needed here; adding one would beat a call site's
      // own `sx`, which two components legitimately set (issue 841).
      borderRadius: theme.vars.shape.radiusLg,
    }),
    // Chip text is `labelSmall` — MUI's stock 13px sat off the ladder.
    label: ({ theme }) => typeScale(theme.typography.labelSmall),
    outlined: ({ theme }) => ({
      background: theme.vars.palette.background.eliteaDefault,
      color: theme.vars.palette.role.text,
    }),
  },
  // The root sets `background.avatar` for every chip. A chip with a colour has the label of that colour
  // (white, or dark on amber) and so was unreadable on it: 1.27:1 for `warning` in the dark scheme.
  // Each colour is written out: the brand pack's reference scan reads only static paths.
  variants: [
    // A tag that only says something is a small plate; one that can be pressed or removed keeps the pill. These are
    // variants and not nested selectors: Emotion writes a nested rule after the call site's `sx`, so it would win over it.
    {
      props: ({ clickable, onDelete }) => !clickable && !onDelete,
      style: ({ theme }) => ({ borderRadius: theme.vars.shape.radiusSm }),
    },
    {
      props: ({ variant, color, clickable, onDelete }) => variant === 'outlined' && color === 'default' && !clickable && !onDelete,
      style: ({ theme }) => ({
        background: theme.vars.palette.role.hover,
        borderColor: 'transparent',
        color: theme.vars.palette.role.textMuted,
      }),
    },
    {
      props: { variant: 'filled', color: 'primary' },
      style: ({ theme }) => ({ background: theme.vars.palette.role.primary, color: theme.vars.palette.primary.contrastText }),
    },
    {
      props: { variant: 'filled', color: 'secondary' },
      style: ({ theme }) => ({ background: theme.vars.palette.secondary.main, color: theme.vars.palette.secondary.contrastText }),
    },
    {
      props: { variant: 'filled', color: 'error' },
      style: ({ theme }) => ({ background: theme.vars.palette.role.dangerFill, color: theme.vars.palette.role.onDangerFill }),
    },
    {
      props: { variant: 'filled', color: 'warning' },
      style: ({ theme }) => ({ background: theme.vars.palette.role.warning, color: theme.vars.palette.warning.contrastText }),
    },
    {
      props: { variant: 'filled', color: 'success' },
      style: ({ theme }) => ({ background: theme.vars.palette.role.success, color: theme.vars.palette.success.contrastText }),
    },
    {
      props: { variant: 'filled', color: 'info' },
      style: ({ theme }) => ({ background: theme.vars.palette.info.main, color: theme.vars.palette.info.contrastText }),
    },
  ],
};
