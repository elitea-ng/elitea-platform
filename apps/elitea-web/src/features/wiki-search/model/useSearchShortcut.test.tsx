/** ⌘K / Ctrl+K opens the search from anywhere on the page (issue 3988). */
import { fireEvent, render } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { isSearchChord, useSearchShortcut } from './useSearchShortcut';

function Probe({ onOpen, enabled }: { readonly onOpen: () => void; readonly enabled: boolean }) {
  useSearchShortcut(onOpen, enabled);
  return <input aria-label="field" />;
}

describe('isSearchChord', () => {
  it('is ⌘K or Ctrl+K, without Alt or Shift', () => {
    const base = { key: 'k', metaKey: false, ctrlKey: false, altKey: false, shiftKey: false };
    expect(isSearchChord({ ...base, metaKey: true })).toBe(true);
    expect(isSearchChord({ ...base, ctrlKey: true, key: 'K' })).toBe(true);
    expect(isSearchChord(base)).toBe(false);
    expect(isSearchChord({ ...base, metaKey: true, shiftKey: true })).toBe(false);
    expect(isSearchChord({ ...base, ctrlKey: true, altKey: true })).toBe(false);
  });
});

describe('useSearchShortcut', () => {
  it('opens even from a field, and leaves a chord another handler took', () => {
    const onOpen = vi.fn();
    const view = render(<Probe onOpen={onOpen} enabled />);
    fireEvent.keyDown(view.getByLabelText('field'), { key: 'k', ctrlKey: true });
    expect(onOpen).toHaveBeenCalledTimes(1);

    const taken = (event: KeyboardEvent) => {
      event.preventDefault();
    };
    document.addEventListener('keydown', taken, { capture: true });
    fireEvent.keyDown(view.getByLabelText('field'), { key: 'k', metaKey: true });
    document.removeEventListener('keydown', taken, { capture: true });
    expect(onOpen).toHaveBeenCalledTimes(1);
  });

  it('does nothing while disabled', () => {
    const onOpen = vi.fn();
    render(<Probe onOpen={onOpen} enabled={false} />);
    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    expect(onOpen).not.toHaveBeenCalled();
  });
});
