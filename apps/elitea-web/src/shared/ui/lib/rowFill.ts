import type { Theme } from '@mui/material/styles';

/**
 * The fill of a chosen row of data, in a table or a list. It is neutral, so the coloured statuses on it stay
 * readable, and the brand colour stays for actions, menus and navigation. It is stronger than `role.hover`.
 */
export function chosenRowFill(theme: Theme): string {
  return `color-mix(in srgb, ${theme.vars.palette.role.textMuted} 14%, transparent)`;
}

/**
 * The word of a status chip on a chosen row. Two soft fills lie over each other there, so the word takes the stronger
 * of the two colours that the chip carries (`toneInkOnChosenRow` in `status-chip/tone.ts`).
 */
export const chosenRowInk = { '& [data-tone][data-variant="chip"]': { color: 'var(--status-ink-chosen)' } } as const;

/** Forced colours drop every fill, so a chosen row also gets an outline there (not colour alone). */
export const chosenRowForcedColors = {
  '@media (forced-colors: active)': { outline: '0.0625rem solid Highlight', outlineOffset: '-0.0625rem' },
} as const;
