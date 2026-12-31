import type { Theme } from '@mui/material/styles';

import { focusRingSx } from '@/shared/brand/focusRing';

type ModalSize = 'simple' | 'default' | 'medium' | 'wide' | 'full';

export function modalSize(variant: 'simple' | 'complex', fullscreen: boolean | 'medium' | 'wide'): ModalSize {
  if (variant === 'simple') return 'simple';
  if (fullscreen === true) return 'full';
  return fullscreen === false ? 'default' : fullscreen;
}

const PAPER_WIDTH: Readonly<Record<ModalSize, { readonly width: string; readonly maxWidth: string }>> = {
  simple: { width: '31.25rem', maxWidth: '60%' },
  default: { width: '37.5rem', maxWidth: '60%' },
  medium: { width: '56.25rem', maxWidth: '92vw' },
  wide: { width: '70rem', maxWidth: '92vw' },
  full: { width: '80vw', maxWidth: '80vw' },
};

export function paperSx(size: ModalSize) {
  return (theme: Theme) => ({
    display: 'flex',
    flexDirection: 'column' as const,
    alignItems: 'flex-start' as const,
    ...PAPER_WIDTH[size],
    ...(size === 'full' ? { height: 'calc(100vh - 10rem)' } : {}),
    backgroundImage: 'none',
    background: size === 'simple'
      ? theme.vars.palette.background.modal.simple
      : theme.vars.palette.background.secondary,
  });
}

export function contentSx(isSimple: boolean, isFullscreen: boolean, hasActions: boolean, scrolls: boolean) {
  return (theme: Theme) => ({
    width: '100%',
    overflow: 'auto' as const,
    // The content takes the paper's height (MUI caps the paper at the viewport)
    // less its header and actions, so a short window or a title that wraps does
    // not leave a sliver of content above the buttons.
    maxHeight: 'none',
    boxSizing: 'border-box' as const,
    color: theme.vars.palette.text.secondary,
    // MUI takes the top padding off the content that follows a title, so scrolled content touched the line under it.
    // `&&` has the weight of that rule, and comes after it.
    ...(isSimple ? {} : { '&&': { paddingTop: theme.spacing(scrolls ? 2 : 0.5), paddingBottom: theme.spacing(hasActions ? 1 : 3) } }),
    // The content that scrolls takes the keyboard focus (`useScrollableRegion`). It is as wide as the paper, which clips a
    // ring drawn outside it, so the ring sits inside.
    '&:focus-visible': focusRingSx(theme, { inset: true }),
    flex: isFullscreen ? 1 : '1 1 auto',
    minHeight: 0,
    background: 'transparent',
    ...(isSimple
      ? {}
      : {
          // The rule says «there is more above or below», so a dialog whose content fits has none.
          borderTop: `0.0625rem solid ${scrolls ? theme.vars.palette.role.border : 'transparent'}`,
          borderBottom: `0.0625rem solid ${scrolls && hasActions ? theme.vars.palette.role.border : 'transparent'}`,
        }),
  });
}
