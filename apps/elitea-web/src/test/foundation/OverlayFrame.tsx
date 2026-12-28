import { useMemo, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import { ThemeProvider, type Theme } from '@mui/material/styles';

type Overlay = 'tooltip' | 'select';

interface OverlayFrameProps {
  readonly children: ReactNode;
  /** A part that opens on a pointer or a key only, held open here. */
  readonly open?: Overlay | undefined;
  /** The size of the frame and the room around its content. A drawer and a toast take the edges of the frame. */
  readonly sx?: Readonly<Record<string, string | number>> | undefined;
}

/**
 * A tooltip, menu, dialog, drawer or toast, shown open inside its block.
 *
 * The app draws these over the window, at the end of the document. Here the
 * theme sends each one to an element at the end of the frame, so it stands in
 * the light or dark half it belongs to and hides nothing from a screen reader.
 * A dialog and a menu take their place in the flow, so the frame is as high as
 * they are. Only the place changes: the surface, the size and the text are the
 * app's.
 */
export function OverlayFrame({ children, open, sx }: OverlayFrameProps): ReactNode {
  const [host, setHost] = useState<HTMLElement | null>(null);
  const theme = useMemo(() => (host ? inPlace(host, open) : null), [host, open]);
  return (
    <Box sx={{ ...frameSx, ...sx }}>
      {theme && <ThemeProvider theme={theme}>{children}</ThemeProvider>}
      <div ref={setHost} />
    </Box>
  );
}

/** With a transform, the frame is what `position: fixed` inside it is measured from. */
const frameSx = { position: 'relative', width: 'max-content', transform: 'translateZ(0)' } as const;

/** Without these two, Popper moves a tooltip that is out of the window to another side of its anchor. */
const STAY_AT_THE_SIDE = [
  { name: 'flip', enabled: false },
  { name: 'preventOverflow', enabled: false },
];

interface Entry {
  readonly defaultProps?: object | undefined;
  readonly styleOverrides?: object | undefined;
}

/** What the theme says of a component, with something added. What the theme has stays. */
export function added<T extends Entry>(own: T | undefined, { defaultProps, styleOverrides }: Entry): T {
  return {
    ...own,
    defaultProps: { ...own?.defaultProps, ...defaultProps },
    styleOverrides: { ...own?.styleOverrides, ...styleOverrides },
  } as T;
}

/** The theme around the frame, with the place of each overlay changed. */
function inPlace(host: HTMLElement, open: Overlay | undefined) {
  return (outer: Theme): Theme => {
    const own = outer.components ?? {};
    const isOpen = (overlay: Overlay) => ({ defaultProps: open === overlay ? { open: true } : {} });
    return {
      ...outer,
      components: {
        ...own,
        MuiPopper: added(own.MuiPopper, { defaultProps: { container: host, modifiers: STAY_AT_THE_SIDE } }),
        MuiTooltip: added(own.MuiTooltip, isOpen('tooltip')),
        MuiSelect: added(own.MuiSelect, isOpen('select')),
        MuiModal: added(own.MuiModal, {
          defaultProps: {
            container: host,
            // MUI takes one modal at a time for open, and hides the others from a screen reader.
            'aria-hidden': false,
            hideBackdrop: true,
            disableAutoFocus: true,
            disableEnforceFocus: true,
            disableRestoreFocus: true,
            disableScrollLock: true,
          },
        }),
        MuiDrawer: added(own.MuiDrawer, { defaultProps: { hideBackdrop: true } }),
        MuiDialog: added(own.MuiDialog, {
          styleOverrides: {
            root: { position: 'relative' },
            // The app limits a dialog to a part of the window; here it has its full width. `&&` outweighs its `sx`.
            container: { '&& > *': { maxWidth: 'none' } },
          },
        }),
        MuiPopover: added(own.MuiPopover, {
          defaultProps: { container: host, anchorReference: 'none', disableScrollLock: true },
          styleOverrides: { root: { position: 'relative' }, paper: { position: 'relative', width: 'max-content' } },
        }),
        MuiMenu: added(own.MuiMenu, { defaultProps: { autoFocus: false, disableAutoFocus: true } }),
        // A toast in the middle starts there, and would wrap its line at the edge of a narrow frame.
        MuiSnackbar: added(own.MuiSnackbar, {
          styleOverrides: { root: { width: 'max-content', maxWidth: 'calc(100% - 48px)' } },
        }),
      },
    };
  };
}
