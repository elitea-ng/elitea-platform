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
 * The form is chosen by `initialWidth`: a number gives the resizable form,
 * anything else the fixed one, so a `width` that is still `undefined` renders
 * a fixed drawer at its content's width rather than a resizable one with no
 * bounds.
 *
 * `modal` opens it over the page with a backdrop: MUI's `temporary` drawer,
 * a `dialog` that traps focus and closes on Escape and on a backdrop click;
 * `onClose` receives the reason (`'escapeKeyDown'` or `'backdropClick'`), so
 * a screen with unsaved edits can ignore a stray backdrop click. Without it
 * the drawer is `persistent`: a named `region` beside the page that closes
 * only through `onClose` from the screen, called with no reason.
 *
 * The resize edge is named `Resize <aria-label>`, so a screen reader does not
 * hear two things with the panel's name.
 *
 * The header is `ResizableDrawerHeader`, composed by the screen as the first
 * child, as `GridTableHeader` is in `GridTable`.
 */
import { useEffect, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Drawer from '@mui/material/Drawer';
import type { ResponsiveStyleValue } from '@mui/system';

import { t } from '@/shared/i18n';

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
  /**
   * Called with MUI's reason when the modal form closes on Escape or on the
   * backdrop; with none when the screen's own close button calls it.
   */
  readonly onClose: (reason?: 'backdropClick' | 'escapeKeyDown') => void;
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
  /**
   * The width as the user leaves it, in px: a screen that keeps the panel's
   * strip clear beside it (the DeepWiki docked chat) follows the drag.
   */
  readonly onWidthChange?: ((width: number) => void) | undefined;
  readonly width?: never;
}

interface FixedWidthProps {
  /** A CSS width, or a responsive one; no edge to drag. */
  readonly width: ResponsiveStyleValue<string>;
  readonly initialWidth?: never;
  readonly minWidth?: never;
  readonly maxWidth?: never;
  readonly onWidthChange?: never;
}

export type ResizableDrawerProps = ResizableDrawerBaseProps & (ResizableWidthProps | FixedWidthProps);

export function ResizableDrawer(props: ResizableDrawerProps) {
  // Two components, so each form calls only the hooks it needs; a drawer
  // that changes form remounts, which no screen does. The resize bounds pick
  // the form, not `width`: a `width` still undefined must not reach
  // `useDrawerResize` with no bounds, where the arithmetic gives NaN.
  return props.initialWidth === undefined ? <FixedDrawer {...props} /> : <DraggableDrawer {...props} />;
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
  onWidthChange,
  children,
  ...shell
}: ResizableDrawerBaseProps & ResizableWidthProps) {
  const { width, isResizing, startResize, nudge } = useDrawerResize({
    initialWidth,
    minWidth,
    maxWidth,
  });
  useEffect(() => {
    onWidthChange?.(width);
  }, [onWidthChange, width]);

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
        aria-label={t('shared.ui.resizableDrawer.resize', 'Resize {{name}}', { name: shell['aria-label'] })}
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
      // gets the reason as its first parameter and never the event.
      onClose={(_event, reason) => onClose(reason)}
      variant={modal ? 'temporary' : 'persistent'}
      slotProps={{
        paper: {
          'aria-label': ariaLabel,
          // The modal form's paper is MUI's `dialog`. The persistent one is a
          // plain div, where a name with no role is prohibited ARIA: a
          // `region` makes it a named landmark beside the page.
          ...(modal ? {} : { role: 'region' }),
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
