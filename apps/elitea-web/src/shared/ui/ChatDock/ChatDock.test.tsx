/**
 * The toolkit chat's dock (#3972, #3990): beside the page when docked, a
 * modal over it when not; a fixed or a resizable docked width.
 */
import { fireEvent, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { ChatDock } from '.';

describe('ChatDock', () => {
  it('docked with a fixed width: a named region beside the page, with its actions and close', () => {
    const onClose = vi.fn();
    renderWithTheme(
      <ChatDock
        open
        onClose={onClose}
        docked
        title="Ask"
        actions={<button type="button">More</button>}
        dockedWidth="26rem"
        closeLabel="Close Ask"
        closeTestId="ask-close"
        data-testid="dock"
      >
        <p>body</p>
      </ChatDock>,
    );
    expect(screen.getByRole('region', { name: 'Ask' })).toBe(screen.getByTestId('dock'));
    expect(screen.queryByRole('separator')).toBeNull();
    expect(screen.getByRole('button', { name: 'More' })).toBeVisible();
    fireEvent.click(screen.getByTestId('ask-close'));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('docked with bounds: an edge to drag, and the width reported', () => {
    const onDockedWidth = vi.fn();
    renderWithTheme(
      <ChatDock
        open
        onClose={() => {}}
        docked
        title="Wiki chat"
        dockedWidth={{ initial: 480, min: 352, max: 800 }}
        onDockedWidth={onDockedWidth}
        closeLabel="Close"
        data-testid="dock"
      >
        <p>body</p>
      </ChatDock>,
    );
    expect(screen.getByRole('separator', { name: 'Resize Wiki chat' })).toHaveAttribute('aria-valuenow', '480');
    expect(onDockedWidth).toHaveBeenLastCalledWith(480);
  });

  it('not docked: a modal dialog that closes on Escape', () => {
    const onClose = vi.fn();
    renderWithTheme(
      <ChatDock open onClose={onClose} docked={false} title="Ask" dockedWidth="26rem" closeLabel="Close" data-testid="dock">
        <p>body</p>
      </ChatDock>,
    );
    fireEvent.keyDown(screen.getByRole('dialog', { name: 'Ask' }), { key: 'Escape' });
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
