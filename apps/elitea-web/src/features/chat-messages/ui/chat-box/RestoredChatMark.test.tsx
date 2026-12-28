import { ThemeProvider } from '@mui/material/styles';
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { RestoredChatMark } from './RestoredChatMark';

describe('RestoredChatMark', () => {
  it('says the chat was restored from a backup, as a list item without a link', () => {
    render(
      <ThemeProvider theme={buildEliteaTheme(DEFAULT_BRAND_PACK)} defaultMode={DEFAULT_COLOR_SCHEME}>
        <ul>
          <RestoredChatMark />
        </ul>
      </ThemeProvider>,
    );
    expect(screen.getByTestId('chat-restored-mark')).toHaveTextContent('Restored from a backup');
    expect(screen.getByRole('listitem')).toBeInTheDocument();
    expect(screen.queryByRole('link')).toBeNull();
  });
});
