/**
 * Where a toolkit chat sits (Inventory Ask #3972, DeepWiki chat #3990):
 * DOCKED beside the page on a wide screen, and over it as a modal drawer
 * below that, full screen on a phone.
 *
 * Lifted out of `widgets/inventory/ui/InventoryAskDock.tsx` when the wiki chat
 * became the second user: the two differed only in their titles, their test
 * ids and whether the docked form can be dragged wider.
 *
 * DOCKED, THE PAGE GIVES UP THE PANEL'S STRIP. A persistent drawer is drawn
 * over the page, so the screen keeps that strip clear: a fixed `dockedWidth`
 * is a CSS width it can reserve as is; a resizable one reports its width
 * through `onDockedWidth` as the user drags it.
 */
import type { ReactNode } from 'react';

import CloseIcon from '@mui/icons-material/Close';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { ResizableDrawer } from '../ResizableDrawer';

const headerSx: SxProps<Theme> = {
  display: 'flex',
  alignItems: 'center',
  gap: 1,
  paddingX: 2,
  paddingY: 1,
  borderBottomWidth: '0.0625rem',
  borderBottomStyle: 'solid',
  borderBottomColor: 'role.border',
  flexShrink: 0,
};
const titleSx: SxProps<Theme> = { flex: 1, minWidth: 0 };
const actionsSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 0.5, flexShrink: 0 };

/** The modal form: full screen on a phone, most of the screen above that. */
const MODAL_WIDTH = { xs: '100%', sm: '75vw', md: '60vw' } as const;

/** A docked panel the user can drag wider, with its bounds in px. */
export interface ChatDockResize {
  readonly initial: number;
  readonly min: number;
  readonly max: number;
}

export interface ChatDockProps {
  readonly open: boolean;
  readonly onClose: () => void;
  /** Beside the page (a wide screen) or over it. */
  readonly docked: boolean;
  readonly title: string;
  /** Controls left of the close button (sessions, expand). */
  readonly actions?: ReactNode;
  /** The docked width: a CSS width, or resize bounds. */
  readonly dockedWidth: string | ChatDockResize;
  /** A resizable docked panel's width as the user leaves it, in px. */
  readonly onDockedWidth?: ((width: number) => void) | undefined;
  readonly closeLabel: string;
  readonly 'data-testid': string;
  readonly closeTestId?: string | undefined;
  readonly children: ReactNode;
}

function DockHeader({
  title,
  actions,
  closeLabel,
  closeTestId,
  onClose,
}: Pick<ChatDockProps, 'title' | 'actions' | 'closeLabel' | 'closeTestId' | 'onClose'>): React.JSX.Element {
  return (
    <Box sx={headerSx}>
      <Typography variant="headingSmall" sx={titleSx} noWrap>
        {title}
      </Typography>
      <Box sx={actionsSx}>
        {actions}
        <IconButton size="small" aria-label={closeLabel} data-testid={closeTestId} onClick={onClose}>
          <CloseIcon fontSize="small" />
        </IconButton>
      </Box>
    </Box>
  );
}

export function ChatDock({
  open,
  onClose,
  docked,
  title,
  actions,
  dockedWidth,
  onDockedWidth,
  closeLabel,
  closeTestId,
  children,
  'data-testid': testId,
}: ChatDockProps): React.JSX.Element {
  const content = (
    <>
      <DockHeader title={title} actions={actions} closeLabel={closeLabel} closeTestId={closeTestId} onClose={onClose} />
      {children}
    </>
  );
  const shell = { open, onClose: () => { onClose(); }, 'aria-label': title, 'data-testid': testId };
  if (!docked) {
    return (
      <ResizableDrawer {...shell} modal width={MODAL_WIDTH}>
        {content}
      </ResizableDrawer>
    );
  }
  if (typeof dockedWidth === 'string') {
    return (
      <ResizableDrawer {...shell} width={dockedWidth}>
        {content}
      </ResizableDrawer>
    );
  }
  return (
    <ResizableDrawer
      {...shell}
      initialWidth={dockedWidth.initial}
      minWidth={dockedWidth.min}
      maxWidth={dockedWidth.max}
      onWidthChange={onDockedWidth}
    >
      {content}
    </ResizableDrawer>
  );
}
