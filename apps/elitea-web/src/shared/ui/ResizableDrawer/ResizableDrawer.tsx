/**
 * The side panel of ELITEA NG (ADR-0062 decision 4, the side panel family): a
 * right-anchored drawer over or beside the page.
 *
 * Generic on purpose: it knows nothing about what it holds. It has two forms,
 * and the type allows one of them only:
 *
 * - **Resizable** (`initialWidth`, `minWidth`, `maxWidth`): the user drags the
 *   left edge or moves it with the arrow keys. The DeepWiki chat was its first
 *   consumer; the resize arithmetic lives in `useDrawerResize`, which is where
 *   the behaviour is tested.
 * - **Fixed** (`width`): a width the screen gives, a responsive value too
 *   (`{ xs: '100%', md: '75vw' }`), and no edge to drag — the admin panels and
 *   the canvas editors.
 *
 * `modal` opens it over the page with a backdrop: MUI's `temporary` drawer,
 * a `dialog` that traps focus and closes on Escape and on a backdrop click.
 * Without it the drawer is `persistent`: it sits beside the page and closes
 * only through `onClose` from the screen.
 *
 * The header is `ResizableDrawerHeader`, composed by the screen as the first
 * child, as `GridTableHeader` is in `GridTable`.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Drawer from '@mui/material/Drawer';
import type { ResponsiveStyleValue } from '@mui/system';

import { useDrawerResize } from './useDrawerResize';

/**
 * How far one arrow-key press moves the edge.
 *
 * ArrowLeft WIDENS, because the drawer is anchored right and the edge the user
 * is holding moves left as it grows — the key matches the direction the handle
 * travels, not the direction the number goes.
 */
const KEYBOARD_STEP_PX = 24;

interface ResizableDrawerBaseProps {
  readonly open: boolean;
  readonly onClose: () => void;
  readonly children: ReactNode;
  readonly 'aria-label': string;
  readonly 'data-testid'?: string;
  /** Over the page with a backdrop (MUI `temporary`); beside it when false (`persistent`, the default). */
  readonly modal?: boolean;
}

interface ResizableWidthProps {
  /** Width bounds in CSS pixels: the drag measures the pointer, so the arithmetic is px by nature. */
  readonly initialWidth: number;
  readonly minWidth: number;
  readonly maxWidth: number;
  readonly width?: never;
}

interface FixedWidthProps {
  /** A CSS width, or a responsive one; no edge to drag. */
  readonly width: ResponsiveStyleValue<string>;
  readonly initialWidth?: never;
  readonly minWidth?: never;
  readonly maxWidth?: never;
}

export type ResizableDrawerProps = ResizableDrawerBaseProps & (ResizableWidthProps | FixedWidthProps);

export function ResizableDrawer(props: ResizableDrawerProps) {
  // Two components, so each form calls only the hooks it needs; a drawer
  // that changes form remounts, which no screen does.
  return props.width === undefined ? <DraggableDrawer {...props} /> : <FixedDrawer {...props} />;
}

function FixedDrawer({ width, children, ...shell }: ResizableDrawerBaseProps & FixedWidthProps) {
  return (
    <DrawerShell {...shell} width={width} isResizing={false}>
      {children}
    </DrawerShell>
  );
}

function DraggableDrawer({
  initialWidth,
  minWidth,
  maxWidth,
  children,
  ...shell
}: ResizableDrawerBaseProps & ResizableWidthProps) {
  const { width, isResizing, startResize, nudge } = useDrawerResize({
    initialWidth,
    minWidth,
    maxWidth,
  });

  return (
    <DrawerShell {...shell} width={width} isResizing={isResizing}>
      {/*
        The ARIA window-splitter pattern: a focusable separator carrying its
        current value, driven by the arrow keys as well as by the pointer. An
        `hr` rather than a div with `role`, so the role is the element's own.
      */}
      <Box
        component="hr"
        tabIndex={0}
        aria-orientation="vertical"
        aria-label={shell['aria-label']}
        aria-valuenow={width}
        aria-valuemin={minWidth}
        aria-valuemax={maxWidth}
        onMouseDown={startResize}
        onKeyDown={(event) => {
          if (event.key === 'ArrowLeft') {
            event.preventDefault();
            nudge(KEYBOARD_STEP_PX);
          } else if (event.key === 'ArrowRight') {
            event.preventDefault();
            nudge(-KEYBOARD_STEP_PX);
          }
        }}
        sx={{
          margin: 0,
          border: 'none',
          position: 'absolute',
          left: 0,
          top: 0,
          bottom: 0,
          width: (theme) => theme.spacing(0.75),
          cursor: 'col-resize',
          zIndex: 1,
          '&:hover': { bgcolor: 'action.hover' },
        }}
      />
      {children}
    </DrawerShell>
  );
}

interface DrawerShellProps extends ResizableDrawerBaseProps {
  readonly width: ResponsiveStyleValue<string> | number;
  readonly isResizing: boolean;
}

function DrawerShell({
  open,
  onClose,
  children,
  modal = false,
  width,
  isResizing,
  'aria-label': ariaLabel,
  'data-testid': dataTestId,
}: DrawerShellProps) {
  return (
    <Drawer
      anchor="right"
      open={open}
      // MUI calls `onClose(event, reason)`. Wrapped, so a screen's handler
      // with optional parameters never receives the event as its first one.
      onClose={() => onClose()}
      variant={modal ? 'temporary' : 'persistent'}
      slotProps={{
        paper: {
          'aria-label': ariaLabel,
          // `data-*` is not on the Paper slot's prop type, and spreading it in
          // is how the attribute still reaches the DOM. Keeping it on the PAPER
          // rather than on the Drawer root matters: `variant="persistent"`
          // renders the root even when closed, so a testid there would resolve
          // to a hidden element and every "is the drawer open" assertion would
          // pass whether it was or not.
          ...(dataTestId === undefined ? {} : { 'data-testid': dataTestId }),
          sx: {
            width,
            display: 'flex',
            flexDirection: 'column',
            // The transition is dropped WHILE dragging: an animated width
            // lags the pointer and the handle visibly detaches from the edge.
            transition: isResizing ? 'none' : undefined,
          },
        },
      }}
    >
      {children}
    </Drawer>
  );
}
