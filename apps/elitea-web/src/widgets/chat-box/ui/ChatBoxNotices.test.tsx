import { act, renderHook, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { ChatBoxNotices } from './ChatBoxNotices';
import { useCopyNotice } from './hooks/useCopyNotice';

async function copied(done: boolean, format?: 'markdown' | 'text') {
  const copy = vi.fn((_message: string, _format?: 'markdown' | 'text') => Promise.resolve(done));
  const { result } = renderHook(() => useCopyNotice<string>(copy));
  await act(async () => { result.current.handleCopy('hello', format); await Promise.resolve(); });
  // The plain Copy passes the message alone; the plain-text choice passes its format too.
  expect(copy.mock.calls[0]).toEqual(format === undefined ? ['hello'] : ['hello', format]);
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

  it('announces a copy of the plain text', async () => {
    await copied(true, 'text');
    expect(screen.getByRole('alert')).toHaveTextContent('Copied');
  });

  it('says what to do when the plain-text copy was refused', async () => {
    await copied(false, 'text');
    expect(screen.getByRole('alert')).toHaveTextContent('The message was not copied. Select its text and copy it.');
  });
});
