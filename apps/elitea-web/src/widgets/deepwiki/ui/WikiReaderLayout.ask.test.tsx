/**
 * The reader's ways into the chat (issue 3990): "Ask about this page" under
 * the table of contents with questions from the page's H2 headings, an "Ask"
 * action on every heading, and the rail giving way to a docked chat.
 *
 * Against the reader before 3990 these fail: the rail's slot was empty and a
 * heading carried only its copy-link button.
 */
import { ThemeProvider } from '@mui/material/styles';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { parseWikiDocument } from '@/entities/wiki';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { WikiAskContext, type WikiAskRequest } from '../model/askContext';
import { suggestedQuestions } from './WikiAskAboutPage';
import { WikiReaderLayout } from './WikiReaderLayout';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const PAGE = [
  '# Router',
  '',
  'Intro.',
  '',
  '## Request flow',
  '',
  'A request enters the router.',
  '',
  '### Middleware',
  '',
  '## Error handling',
  '',
  '## Retries',
  '',
  '## Timeouts',
].join('\n');
const ASK_PAGE = { pageKey: 'wiki_pages/architecture/router.md', page: 'Router' };

function wideScreen(): void {
  Object.defineProperty(window, 'matchMedia', {
    configurable: true,
    value: (query: string) => ({
      matches: query.includes('min-width'),
      media: query,
      onchange: null,
      addListener: () => undefined,
      removeListener: () => undefined,
      addEventListener: () => undefined,
      removeEventListener: () => undefined,
      dispatchEvent: () => false,
    }),
  });
}
const originalMatchMedia = Object.getOwnPropertyDescriptor(window, 'matchMedia');
afterEach(() => {
  if (originalMatchMedia === undefined) Reflect.deleteProperty(window, 'matchMedia');
  else Object.defineProperty(window, 'matchMedia', originalMatchMedia);
});

function show(context: { chatDocked: boolean } | null = { chatDocked: false }) {
  const ask = vi.fn<(request: WikiAskRequest) => void>();
  render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <WikiAskContext.Provider value={context === null ? null : { ask, chatDocked: context.chatDocked }}>
        <WikiReaderLayout
          doc={parseWikiDocument(PAGE)}
          wiki={{}}
          linkFor={(slug) => `#${slug}`}
          renderDiagram={() => null}
          askPage={ASK_PAGE}
        />
      </WikiAskContext.Provider>
    </ThemeProvider>,
  );
  return ask;
}

describe('Ask about this page', () => {
  it('suggests up to three questions from the H2 headings, and none from deeper ones', () => {
    const entries = parseWikiDocument(PAGE).headings.map(({ slug, label, depth }) => ({ slug, label, depth }));
    expect(suggestedQuestions(entries).map((entry) => entry.question)).toEqual([
      'Explain Request flow',
      'Explain Error handling',
      'Explain Retries',
    ]);
  });

  it("prefers the engine's questions for the page (issue 3994 L5), at most three", () => {
    const entries = parseWikiDocument(PAGE).headings.map(({ slug, label, depth }) => ({ slug, label, depth }));
    expect(suggestedQuestions(entries, ['How are retries scheduled?', 'A?', 'B?', 'C?']).map((e) => e.question)).toEqual([
      'How are retries scheduled?',
      'A?',
      'B?',
    ]);
    expect(suggestedQuestions(entries, []).map((e) => e.question)[0]).toBe('Explain Request flow');
  });

  it('opens the chat scoped to the page with the suggestion in the composer', async () => {
    wideScreen();
    const ask = show();
    const box = screen.getByTestId('wiki-ask-page');
    expect(within(box).getAllByTestId('wiki-ask-suggestion')).toHaveLength(3);
    await userEvent.setup().click(within(box).getByText('Explain Error handling'));
    expect(ask).toHaveBeenCalledWith({ scope: { kind: 'page', ...ASK_PAGE }, question: 'Explain Error handling' });
  });

  it('opens the chat about the page with no question from its plain button', async () => {
    wideScreen();
    const ask = show();
    await userEvent.setup().click(screen.getByTestId('wiki-ask-page-open'));
    expect(ask).toHaveBeenCalledWith({ scope: { kind: 'page', ...ASK_PAGE }, question: undefined });
  });

  it('gives way to a docked chat: no rail, no box, the contents in the menu', () => {
    wideScreen();
    show({ chatDocked: true });
    expect(screen.queryByTestId('wiki-ask-page')).toBeNull();
    expect(screen.queryByTestId('wiki-toc')).toBeNull();
    expect(screen.getByTestId('wiki-toc-menu')).toBeVisible();
  });

  it('draws no entry point outside a workspace with a chat', () => {
    wideScreen();
    show(null);
    expect(screen.queryByTestId('wiki-ask-page')).toBeNull();
    expect(screen.queryByTestId('markdown-heading-ask')).toBeNull();
  });
});

describe('a heading’s Ask', () => {
  it('opens the chat scoped to that section, with its text', async () => {
    wideScreen();
    const ask = show();
    const heading = screen.getByRole('heading', { name: /Request flow/ });
    await userEvent.setup().click(within(heading).getByTestId('markdown-heading-ask'));
    expect(ask).toHaveBeenCalledTimes(1);
    const request = ask.mock.calls[0]?.[0];
    expect(request?.question).toBe('Explain Request flow');
    expect(request?.scope).toMatchObject({ kind: 'section', ...ASK_PAGE, slug: 'request-flow', section: 'Request flow' });
    expect(request?.scope.kind === 'section' ? request.scope.text : '').toContain('A request enters the router.');
  });
});
