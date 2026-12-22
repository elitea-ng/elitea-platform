import { act, renderHook, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ChatBoxNotices } from './ChatBoxNotices';
import { useCopyNotice } from './hooks/useCopyNotice';

async function copied(done: boolean) {
  const copy = vi.fn(() => Promise.resolve(done));
  const { result } = renderHook(() => useCopyNotice<string>(copy));
  await act(async () => { result.current.handleCopy('hello'); await Promise.resolve(); });
  expect(copy).toHaveBeenCalledWith('hello');
  renderWithTheme(<ChatBoxNotices copy={result.current.copyNotice} selectionError={{ message: undefined, onDismiss: vi.fn() }} model={{ error: undefined }} />);
}

describe('the copy notice (issue 4336)', () => {
  it('announces a copied message', async () => {
    await copied(true);
    expect(screen.getByRole('alert')).toHaveTextContent('Copied');
    expect(screen.getByTestId('chat-copied-toast')).toBeInTheDocument();
  });

  it('says what to do when the browser refused the copy', async () => {
    await copied(false);
    expect(screen.getByRole('alert')).toHaveTextContent('The message was not copied. Select its text and copy it.');
  });
});
