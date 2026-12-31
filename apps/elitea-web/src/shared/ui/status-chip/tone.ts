import type { Theme } from '@mui/material/styles';

/**
 * The states a status can show. A screen maps its own states onto these
 * (a token that expires soon is `warning`, a failed run is `danger`).
 */
export type StatusTone = 'success' | 'warning' | 'danger' | 'info' | 'neutral';

/**
 * The colour of a tone, as a role (`shared/brand/tokens/legacy-roles.json`):
 * the legacy screens used `status.published` / `success.main` for success,
 * `status.onModeration` / `warning.main` for warning, `text.error` for danger,
 * `info.main` for info and `icon.fill.disabled` for a state with no colour —
 * the same values as these roles in both schemes.
 */
export function toneColor(theme: Theme, tone: StatusTone): string {
  // Static dotted paths only: the reference scan of theme-gate check 7 reads no aliased palette.
  switch (tone) {
    case 'success':
      return theme.vars.palette.role.success;
    case 'warning':
      return theme.vars.palette.role.warning;
    case 'danger':
      return theme.vars.palette.role.danger;
    case 'info':
      return theme.vars.palette.role.signal;
    case 'neutral':
      return theme.vars.palette.role.textDisabled;
  }
}

/** The soft fill of a status: its tone at 14 %, over any surface. A state with no colour takes the neutral fill. */
export function toneSoftFill(theme: Theme, tone: StatusTone): string {
  switch (tone) {
    case 'success':
      return `color-mix(in srgb, ${theme.vars.palette.role.success} 14%, transparent)`;
    case 'warning':
      return `color-mix(in srgb, ${theme.vars.palette.role.warning} 14%, transparent)`;
    case 'danger':
      return `color-mix(in srgb, ${theme.vars.palette.role.danger} 14%, transparent)`;
    case 'info':
      return `color-mix(in srgb, ${theme.vars.palette.role.signal} 14%, transparent)`;
    case 'neutral':
      return theme.vars.palette.role.hover;
  }
}

/**
 * The word on the soft fill. The bare tone reads only 4.0 to 4.4:1 there in the light scheme; a fifth of the text
 * colour lifts it over 4.5:1.
 */
export function toneInk(theme: Theme, tone: StatusTone): string {
  switch (tone) {
    case 'success':
      return `color-mix(in srgb, ${theme.vars.palette.role.success} 80%, ${theme.vars.palette.role.text})`;
    case 'warning':
      return `color-mix(in srgb, ${theme.vars.palette.role.warning} 80%, ${theme.vars.palette.role.text})`;
    case 'danger':
      return `color-mix(in srgb, ${theme.vars.palette.role.danger} 80%, ${theme.vars.palette.role.text})`;
    case 'info':
      return `color-mix(in srgb, ${theme.vars.palette.role.signal} 80%, ${theme.vars.palette.role.text})`;
    case 'neutral':
      return theme.vars.palette.role.textMuted;
  }
}

/** The same word on a chosen row (`lib/rowFill.ts`), whose own fill lies under the soft one: more of the text colour. */
export function toneInkOnChosenRow(theme: Theme, tone: StatusTone): string {
  switch (tone) {
    case 'success':
      return `color-mix(in srgb, ${theme.vars.palette.role.success} 60%, ${theme.vars.palette.role.text})`;
    case 'warning':
      return `color-mix(in srgb, ${theme.vars.palette.role.warning} 60%, ${theme.vars.palette.role.text})`;
    case 'danger':
      return `color-mix(in srgb, ${theme.vars.palette.role.danger} 60%, ${theme.vars.palette.role.text})`;
    case 'info':
      return `color-mix(in srgb, ${theme.vars.palette.role.signal} 60%, ${theme.vars.palette.role.text})`;
    case 'neutral':
      return `color-mix(in srgb, ${theme.vars.palette.role.textMuted} 60%, ${theme.vars.palette.role.text})`;
  }
}
