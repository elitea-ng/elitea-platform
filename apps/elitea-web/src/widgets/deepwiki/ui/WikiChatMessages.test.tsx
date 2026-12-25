import { ThemeProvider } from '@mui/material/styles';
import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { WikiChatMessages } from './WikiChatMessages';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function show(ui: React.ReactElement) {
  return render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      {ui}
    </ThemeProvider>,
  );
}

describe('WikiChatMessages', () => {
  it('renders a question as PLAIN TEXT, not as markdown', () => {
    // A question about code is full of backticks and asterisks. Interpreting
    // it would silently eat what the user typed.
    show(<WikiChatMessages messages={[{ role: 'user', content: 'what does `**x**` do?' }]} streamingText="" />);
    expect(screen.getByText('what does `**x**` do?')).toBeVisible();
  });

  it('renders an answer as markdown', () => {
    const { container } = show(
      <WikiChatMessages messages={[{ role: 'assistant', content: 'see **api/router.go**' }]} streamingText="" />,
    );
    expect(container.querySelector('strong')?.textContent).toBe('api/router.go');
  });

  it('renders a failed answer as an alert rather than as prose', () => {
    show(
      <WikiChatMessages
        messages={[{ role: 'assistant', content: 'Sorry, I encountered an error: broke', isError: true }]}
        streamingText=""
      />,
    );
    expect(screen.getByRole('alert')).toHaveTextContent('broke');
  });

  it('shows the streamed answer under the conversation (DWIKI-012)', () => {
    show(<WikiChatMessages messages={[{ role: 'user', content: 'q' }]} streamingText="half an ans" />);
    expect(screen.getByTestId('wiki-chat-streaming')).toHaveTextContent('half an ans');
  });

  it('shows NOTHING for an empty stream', () => {
    // An empty bubble under every finished answer is worse than no bubble: the
    // user cannot tell it from an answer that came back blank.
    show(<WikiChatMessages messages={[{ role: 'user', content: 'q' }]} streamingText="" />);
    expect(screen.queryByTestId('wiki-chat-streaming')).toBeNull();
  });

  it('shows the sources an answer cites, linking a wiki page into the asked wiki', () => {
    show(
      <WikiChatMessages
        messages={[{ role: 'assistant', content: 'See <wiki_page: architecture/router#flow> and <code_source: a/b.go:L1-L9>.' }]}
        streamingText=""
        toolkitId={'00000041-0000-4000-8001-000000000000'}
      />,
    );
    expect(screen.getByTestId('wiki-chat-sources')).toBeVisible();
    expect(screen.getByLabelText('Wiki page: router › flow').closest('a')?.getAttribute('href')).toBe(
      '/deepwiki/00000041-0000-4000-8001-000000000000?page=architecture%2Frouter#flow',
    );
    expect(screen.getByLabelText('Code: a/b.go · L1–9').closest('a')).toBeNull();
  });

  it("links a cited code range to the code host at the open wiki version's commit", () => {
    show(
      <WikiChatMessages
        messages={[{ role: 'assistant', content: 'See <code_source: a/b.go:L1-L9>.' }]}
        streamingText=""
        toolkitId={'00000041-0000-4000-8001-000000000000'}
        manifest={{
          wiki_id: 'acme--notes--main',
          repository: 'acme/notes',
          provider_type: 'github',
          commit_hash: '0123456789abcdef0123456789abcdef01234567',
          pages: [],
        }}
      />,
    );
    expect(screen.getByLabelText('Code: a/b.go · L1–9').closest('a')?.getAttribute('href')).toBe(
      'https://github.com/acme/notes/blob/0123456789abcdef0123456789abcdef01234567/a/b.go#L1-L9',
    );
  });

  it('shows no sources row for an answer without markers', () => {
    show(<WikiChatMessages messages={[{ role: 'assistant', content: 'plain' }]} streamingText="" toolkitId={'00000041-0000-4000-8001-000000000000'} />);
    expect(screen.queryByTestId('wiki-chat-sources')).toBeNull();
  });
});
