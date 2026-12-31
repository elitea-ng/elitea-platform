import type { ReactElement, ReactNode } from 'react';

import Box from '@mui/material/Box';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';
import type { SystemStyleObject } from '@mui/system';

import { focusRingSx } from '@/shared/brand/focusRing';
import { sizeRem } from '@/shared/brand/sizes';
import { visuallyHidden } from '@/shared/lib/visuallyHidden';

import { isEmptyNode } from '../lib/isEmptyNode';
import { StatusDot } from './StatusDot';
import { toneColor, toneInk, toneInkOnChosenRow, toneSoftFill, type StatusTone } from './tone';

/**
 * - `label` (default): the icon, or a dot, in the tone's colour and the word in body text, no border — the
 *   legacy run history (`RunStatusCell`), the status filter (`StatusOptionLabel`) and the token expiry
 *   (`ExpiryInDays`);
 * - `chip`: a small plate on the soft fill of the tone, the word in the same tone, with no dot and no outline; an
 *   icon only when the caller gives one;
 * - `text`: the icon and the word in the tone's colour (a neutral word in body text), no border — `ScheduleRunStatusChip variant="text"`;
 * - `icon`: the icon alone; the word stays for screen readers — `ScheduleRunStatusChip variant="icon"`.
 */
export type StatusChipVariant = 'label' | 'chip' | 'text' | 'icon';

interface StatusChipBaseProps {
  readonly tone: StatusTone;
  /** The word for the state. With `variant="icon"` only screen readers get it. */
  readonly label: ReactNode;
  /** A `16px` icon drawn in `currentColor`; without one the status shows a dot, and a `chip` only its word. */
  readonly icon?: ReactNode;
  /** A longer explanation, on hover and on keyboard focus: the status then takes a tab stop. The word stays its name. */
  readonly tooltip?: string | undefined;
  readonly 'data-testid'?: string | undefined;
}

/**
 * `muted` belongs to the `label` variant only, so the type refuses it on the
 * others instead of ignoring it.
 */
export type StatusChipProps = StatusChipBaseProps &
  (
    | {
        readonly variant?: 'label';
        /** The word in `role.textMuted`, for a state that is over (the legacy «Expired»). */
        readonly muted?: boolean;
      }
    | { readonly variant: Exclude<StatusChipVariant, 'label'>; readonly muted?: never }
  );

/**
 * The status of ELITEA NG (ADR-0062 decision 4, the status family): one component for a state shown by colour.
 * The legacy app had no shared status chip either; this one is built from what the legacy screens do (the legacy
 * solution first). `chip`, `text` and `icon` are the three variants of
 * `apps/elitea-ui/src/[fsd]/features/schedule/ui/ScheduleRunStatusChip.jsx`; `label` is the dot or icon with a word
 * that three other legacy screens write by hand. The colour comes from the tone (`role.success`, `role.warning`,
 * `role.danger`, `role.signal`, `role.textDisabled`), never from the call site.
 *
 * The legacy chip was a MUI `Chip` restyled through its inner classes; here the plate is a `Box`, so no inner MUI
 * class is styled (R-T6). Its radius is `radiusSm`, the brand guide's radius of a chip, as a tag has it.
 *
 * A coloured MUI `Chip` outside `shared/ui` is counted by theme-gate check 10 (`[status-chip]`); a tag or a value in
 * a field (a `Chip` with no `color`) is not a status and is not counted.
 *
 * Not ported: the schedule chip's spinner for a running state — no NG screen shows one on a status yet.
 */
export function StatusChip({
  tone,
  label,
  icon,
  variant = 'label',
  muted = false,
  tooltip,
  'data-testid': dataTestId,
}: StatusChipProps): ReactNode {
  // The word of `text` takes the tone's colour; a neutral word stays body text (legacy cancelled and skipped runs
  // are `text.secondary`, = `role.text`), as the disabled colour is too faint for text (axe, 3.5:1 in dark).
  const toneSx = (theme: Theme) => ({
    '--status-tone': toneColor(theme, tone),
    '--status-word': tone === 'neutral' ? theme.vars.palette.role.text : toneColor(theme, tone),
  });
  const mark = (
    <Box
      component="span"
      aria-hidden
      sx={markSx}
    >
      {icon ?? <StatusDot tone={tone} />}
    </Box>
  );

  // An empty explanation is none: it must not add a tab stop with nothing on it.
  const explained = tooltip !== undefined && tooltip !== '';
  const tabIndex = explained ? 0 : undefined;
  const withTooltip = (status: ReactElement): ReactNode =>
    explained ? (
      <Tooltip
        title={tooltip}
        describeChild
      >
        {status}
      </Tooltip>
    ) : (
      status
    );

  if (variant === 'icon') {
    return withTooltip(
      <Box
        component="span"
        data-testid={dataTestId}
        data-tone={tone}
        data-variant={variant}
        tabIndex={tabIndex}
        sx={[iconOnlySx, toneSx, focusSx]}
      >
        {mark}
        <Box
          component="span"
          sx={visuallyHidden}
        >
          {label}
        </Box>
      </Box>,
    );
  }

  return withTooltip(
    <Box
      component="span"
      data-testid={dataTestId}
      data-tone={tone}
      data-variant={variant}
      tabIndex={tabIndex}
      sx={[rowSx, variant === 'chip' && chipSx(tone), variant === 'text' && textSx, toneSx, focusSx]}
    >
      {variant === 'chip' && isEmptyNode(icon) ? null : mark}
      <Typography
        component="span"
        variant={variant === 'label' ? 'bodySmall' : 'labelSmall'}
        sx={[wordSx, wordColorSx(variant, muted)]}
      >
        {label}
      </Typography>
    </Box>,
  );
}

/** Only a status with a tooltip can take the focus. */
const focusSx = (theme: Theme): SystemStyleObject<Theme> => ({
  '&:focus-visible': focusRingSx(theme),
});

/** The icon slot: `16px`, in the tone's colour (the svg icons fill with `currentColor`). */
const markSx: SystemStyleObject<Theme> = {
  display: 'inline-flex',
  alignItems: 'center',
  justifyContent: 'center',
  flexShrink: 0,
  color: 'var(--status-tone)',
  '& svg': { width: '1rem', height: '1rem' },
};

// Legacy `ExpiryInDays`: the icon and the word `8px` apart (scale step 1).
const rowSx: SystemStyleObject<Theme> = { display: 'inline-flex', alignItems: 'center', gap: 1, minWidth: 0, maxWidth: '100%' };

// A soft plate, 24px high. It has no outline and no pill, so it does not look like a button.
const chipSx = (tone: StatusTone) => (theme: Theme): SystemStyleObject<Theme> => ({
  boxSizing: 'border-box',
  height: sizeRem(24),
  gap: 0.5,
  paddingX: 1,
  borderRadius: theme.vars.shape.radiusSm,
  background: toneSoftFill(theme, tone),
  color: toneInk(theme, tone),
  '--status-ink-chosen': toneInkOnChosenRow(theme, tone),
});

// Legacy `text`: no outline and no fill, the word in the tone's colour (a neutral one in body text), `4px` from the
// icon.
const textSx: SystemStyleObject<Theme> = { gap: 0.5, color: 'var(--status-word)' };

const wordSx: SystemStyleObject<Theme> = { minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' };

/**
 * The word's colour, in `sx`: MUI's `Typography` `color` prop takes only palette keys (`primary`, `textSecondary`),
 * so a path such as `role.text` there writes no CSS and the word would inherit its parent's colour. `text` keeps the
 * row's `--status-word`.
 */
function wordColorSx(variant: StatusChipVariant, muted: boolean): (theme: Theme) => SystemStyleObject<Theme> {
  return (theme: Theme) => {
    if (variant === 'text' || variant === 'chip') return { color: 'inherit' };
    return { color: muted && variant === 'label' ? theme.vars.palette.role.textMuted : theme.vars.palette.role.text };
  };
}

// Legacy: a `20px` box around the icon. `relative` holds the hidden word (absolute) inside the box, so it adds no
// scroll extent to a far-away positioned ancestor.
const iconOnlySx: SystemStyleObject<Theme> = {
  position: 'relative',
  display: 'inline-flex',
  alignItems: 'center',
  justifyContent: 'center',
  width: '1.25rem',
  height: '1.25rem',
};
