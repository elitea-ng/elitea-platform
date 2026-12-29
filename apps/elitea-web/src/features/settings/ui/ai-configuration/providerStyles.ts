import type { Theme } from '@mui/material/styles';

/** The radius of a card or a panel on this page: the theme's, not a number. */
export const cardRadiusSx = (theme: Theme) => ({ borderRadius: theme.vars.shape.radiusMd });
