import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import Dialog from '@mui/material/Dialog';
import Snackbar from '@mui/material/Snackbar';
import Tooltip from '@mui/material/Tooltip';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { added, OverlayFrame } from './OverlayFrame';

describe('overlay frame', () => {
  it('draws a dialog inside the block, and hides nothing around it from a screen reader', () => {
    renderWithTheme(
      <div data-testid="block">
        <button type="button">Outside</button>
        <OverlayFrame>
          <Dialog open slotProps={{ paper: { 'aria-label': 'Delete' } }}>
            text
          </Dialog>
        </OverlayFrame>
      </div>,
    );
    expect(screen.getByTestId('block')).toContainElement(screen.getByRole('dialog', { name: 'Delete' }));
    expect(screen.getByRole('button', { name: 'Outside' })).toBeInTheDocument();
  });

  it('holds a tooltip open only when it is asked to', () => {
    const sample = (
      <Tooltip title="Hint" describeChild>
        <button type="button">Name</button>
      </Tooltip>
    );
    const { unmount } = renderWithTheme(<OverlayFrame>{sample}</OverlayFrame>);
    expect(screen.queryByRole('tooltip')).toBeNull();
    unmount();
    renderWithTheme(<OverlayFrame open="tooltip">{sample}</OverlayFrame>);
    expect(screen.getByRole('tooltip')).toHaveTextContent('Hint');
  });

  // jsdom applies no media query, so MUI places a toast here as it does in a window under 600px.
  it.each([
    ['left', { left: '24px', right: 'auto' }],
    ['center', { left: '50%', right: 'auto' }],
    ['right', { left: 'auto', right: '24px' }],
  ] as const)('keeps a toast at the %s of the frame in a narrow window', (horizontal, side) => {
    renderWithTheme(
      <OverlayFrame>
        <Snackbar open data-testid="toast" anchorOrigin={{ vertical: 'top', horizontal }} message="Saved" />
      </OverlayFrame>,
    );
    expect(screen.getByTestId('toast')).toHaveStyle(side);
  });

  it('adds to what the theme says of a component, and drops nothing of it', () => {
    const own = {
      defaultProps: { arrow: true, slotProps: { popper: { id: 'theme' } } },
      styleOverrides: { tooltip: { opacity: 1 }, popper: { opacity: 1 } },
      variants: [],
    };
    const more = {
      defaultProps: { open: true, slotProps: { popper: { role: 'note' }, arrow: { id: 'more' } } },
      styleOverrides: { popper: { zIndex: 1 } },
    };
    expect(added(own, more)).toEqual({
      defaultProps: {
        arrow: true,
        open: true,
        slotProps: { popper: { id: 'theme', role: 'note' }, arrow: { id: 'more' } },
      },
      styleOverrides: { tooltip: { opacity: 1 }, popper: [{ opacity: 1 }, { zIndex: 1 }] },
      variants: [],
    });
  });
});
