import { act, fireEvent, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { NoticeToast } from './NoticeToast';

describe('NoticeToast', () => {
  it('shows nothing without a message', () => {
    render(
      <NoticeToast
        message={undefined}
        onClose={vi.fn()}
      />,
    );
    expect(screen.queryByTestId('notice-toast')).not.toBeInTheDocument();
  });

  it('shows the message as a success and closes from its button', async () => {
    const onClose = vi.fn();
    render(
      <NoticeToast
        message="Saved."
        onClose={onClose}
        testId="saved"
      />,
    );
    const toast = screen.getByTestId('saved');
    expect(toast).toHaveTextContent('Saved.');
    expect(toast).toHaveClass('MuiAlert-colorSuccess');
    await userEvent.click(within(toast).getByRole('button', { name: /close/i }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('stays open on a click elsewhere on the page', () => {
    const onClose = vi.fn();
    render(
      <div>
        <button type="button">elsewhere</button>
        <NoticeToast
          message="Moved."
          onClose={onClose}
        />
      </div>,
    );
    fireEvent.click(screen.getByRole('button', { name: 'elsewhere' }));
    expect(onClose).not.toHaveBeenCalled();
  });

  it('closes on its own after a while', () => {
    vi.useFakeTimers();
    try {
      const onClose = vi.fn();
      render(
        <NoticeToast
          message="Created."
          onClose={onClose}
        />,
      );
      act(() => {
        vi.advanceTimersByTime(5000);
      });
      expect(onClose).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it('closes when another notice opens, so two never draw over each other', () => {
    const closeFirst = vi.fn();
    const { rerender } = render(
      <>
        <NoticeToast
          message="Deleted."
          onClose={closeFirst}
          testId="first"
        />
        <NoticeToast
          message={undefined}
          onClose={vi.fn()}
          testId="second"
        />
      </>,
    );
    expect(closeFirst).not.toHaveBeenCalled();
    rerender(
      <>
        <NoticeToast
          message="Deleted."
          onClose={closeFirst}
          testId="first"
        />
        <NoticeToast
          message="Folder created."
          onClose={vi.fn()}
          testId="second"
        />
      </>,
    );
    expect(closeFirst).toHaveBeenCalledTimes(1);
  });
});
