/**
 * The header and the body of a side panel (ADR-0062 decision 4, the side
 * panel family), composed by the screen inside `ResizableDrawer`:
 *
 *   <ResizableDrawer open={…} onClose={onClose} width={{ xs: '100%', md: '75vw' }} modal aria-label={title}>
 *     <ResizableDrawerHeader title={title} subtitle={who} actions={<RefreshButton />} onClose={onClose} />
 *     <ResizableDrawerBody>…</ResizableDrawerBody>
 *   </ResizableDrawer>
 *
 * Ported from the legacy pipeline node panel (`apps/elitea-ui/src/[fsd]/
 * features/pipelines/flow-editor/ui/node-panel/NodeConfigPanelHeader.jsx`),
 * the one side panel header of the legacy app: a rule under the header, the
 * title and one line under it, the actions and the close button on the right
 * as tertiary icon buttons. Its padding `0.75rem 1rem 0.75rem 1.5rem` is steps
 * 1.5, 2 and 3 of the scale, so comfortable density keeps its pixels.
 *
 * Deviations from the baseline: the title is `headingSmall` (an `h2`, the
 * theme's drawer title, `MuiTypography` `variantMapping`) as on the NG admin
 * panels, and the close button has no tooltip — its label is its name.
 */
import type { ReactNode } from 'react';

import CloseIcon from '@mui/icons-material/Close';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

// The rule in longhands: `borderBottomColor` takes the palette path, so the
// colour is a role a test can read back.
const headerSx: SxProps<Theme> = {
  display: 'flex',
  alignItems: 'center',
  gap: 1.5,
  paddingY: 1.5,
  paddingRight: 2,
  paddingLeft: 3,
  borderBottomWidth: '0.0625rem',
  borderBottomStyle: 'solid',
  borderBottomColor: 'role.border',
  flexShrink: 0,
};

// `minWidth: 0` lets a long title wrap inside the row instead of pushing the
// close button out of the panel.
const textSx = { display: 'flex', flexDirection: 'column', flex: 1, minWidth: 0 } as const;

const titleSx = { overflowWrap: 'anywhere' } as const;

// The colour is in `sx`: Typography's `color` prop takes palette keys only,
// so a dotted path there writes no CSS.
const subtitleSx = { color: 'role.textMuted', overflowWrap: 'anywhere' } as const;

const actionsSx = { display: 'flex', alignItems: 'center', gap: 0.5, flexShrink: 0 } as const;

// `overflow: auto`, not `scroll`: a body that fits shows no empty scrollbar
// tracks. `minHeight: 0` lets the body shrink inside the paper's column, so
// the body scrolls and the header stays. `position: relative` makes the body
// the containing block of what it scrolls: without it, visually hidden text
// in the content is placed in the paper and gives it a second scrollbar.
const bodySx = {
  position: 'relative',
  display: 'flex',
  flexDirection: 'column',
  gap: 1.5,
  paddingY: 2,
  paddingX: 3,
  flex: 1,
  minHeight: 0,
  overflow: 'auto',
} as const;

export interface ResizableDrawerHeaderProps {
  /** The panel's title, an `h2`. */
  readonly title: ReactNode;
  /** One line under the title, in the muted text role (`role.textMuted`). */
  readonly subtitle?: ReactNode;
  /** Icon buttons left of the close button (refresh, history). */
  readonly actions?: ReactNode;
  readonly onClose: () => void;
  readonly 'data-testid'?: string | undefined;
}

/** `null`, `undefined`, `false` and `''` render nothing in React: no line, no slot. */
function isEmpty(node: ReactNode): boolean {
  return node === null || node === undefined || node === false || node === '';
}

export function ResizableDrawerHeader({
  title,
  subtitle,
  actions,
  onClose,
  'data-testid': dataTestId,
}: ResizableDrawerHeaderProps) {
  return (
    <Box sx={headerSx} data-testid={dataTestId}>
      <Box sx={textSx}>
        <Typography variant="headingSmall" sx={titleSx}>
          {title}
        </Typography>
        {isEmpty(subtitle) ? null : (
          <Typography variant="bodySmall" sx={subtitleSx}>
            {subtitle}
          </Typography>
        )}
      </Box>
      <Box sx={actionsSx}>
        {isEmpty(actions) ? null : actions}
        {/* Wrapped: the screen often passes the drawer's `onClose`, whose first parameter is a reason, not the click event. */}
        <IconButton color="tertiary" onClick={() => onClose()} aria-label={t('shared.ui.resizableDrawer.close', 'Close')}>
          <CloseIcon fontSize="small" />
        </IconButton>
      </Box>
    </Box>
  );
}

export interface ResizableDrawerBodyProps {
  readonly children: ReactNode;
  readonly 'data-testid'?: string | undefined;
}

/** The panel's content under the header: padded on the scale, and the part that scrolls. */
export function ResizableDrawerBody({ children, 'data-testid': dataTestId }: ResizableDrawerBodyProps) {
  return (
    <Box sx={bodySx} data-testid={dataTestId}>
      {children}
    </Box>
  );
}
