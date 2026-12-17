/**
 * `headingAnchors` (issue 3986): off by default and then the markup is
 * exactly what it was; on, every top-level heading carries the caller's id and
 * a copy-link button that copies the caller's URL.
 */
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { Markdown } from '.';

const SOURCE = '# Title\n\nText.\n\n## Usage\n\n### Deep\n\n```bash\n# not a heading\n```';

afterEach(() => {
  vi.restoreAllMocks();
});

describe('Markdown headingAnchors', () => {
  it('off: headings have no id and no button — the markup consumers had before', () => {
    const { container } = renderWithTheme(<Markdown>{SOURCE}</Markdown>);
    const headings = Array.from(container.querySelectorAll('h1, h2, h3'));
    expect(headings).toHaveLength(3);
    for (const heading of headings) expect(heading).not.toHaveAttribute('id');
    expect(screen.queryByTestId('markdown-heading-copy-link')).toBeNull();
  });

  it('off renders the same HTML as an anchors object with no ids', () => {
    const plain = renderWithTheme(<Markdown>{SOURCE}</Markdown>).container.innerHTML;
    const empty = renderWithTheme(<Markdown headingAnchors={{ ids: [] }}>{SOURCE}</Markdown>).container.innerHTML;
    // Same headings, ids and all; only the emotion class names may differ.
    const shape = (html: string) => html.replace(/class="[^"]*"/g, '');
    expect(shape(empty)).toBe(shape(plain));
  });

  it('on: ids in order, top-level headings only, never from fenced code', () => {
    const { container } = renderWithTheme(
      <Markdown headingAnchors={{ ids: ['title', 'usage', 'deep', 'extra'] }}>{SOURCE}</Markdown>,
    );
    expect(Array.from(container.querySelectorAll('[id]')).map((element) => element.id)).toEqual([
      'title',
      'usage',
      'deep',
    ]);
  });

  it('a heading past the end of the ids gets none', () => {
    const { container } = renderWithTheme(<Markdown headingAnchors={{ ids: ['title'] }}>{SOURCE}</Markdown>);
    expect(container.querySelector('h1')).toHaveAttribute('id', 'title');
    expect(container.querySelector('h2')).not.toHaveAttribute('id');
  });

  it('copies the link the caller builds, and says so', async () => {
    const writeText = vi.fn(() => Promise.resolve());
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } });
    renderWithTheme(
      <Markdown headingAnchors={{ ids: ['title', 'usage'], linkFor: (id) => `https://x.test/?page=a#${id}` }}>
        {SOURCE}
      </Markdown>,
    );
    const usage = screen.getByRole('heading', { level: 2 });
    const button = within(usage).getByRole('button', { name: 'Copy link to this section' });
    fireEvent.click(button);
    await waitFor(() => {
      expect(writeText).toHaveBeenCalledWith('https://x.test/?page=a#usage');
    });
    expect(await within(usage).findByRole('button', { name: 'Link copied' })).toBeInTheDocument();
  });

  it('shows no copy button without a link builder', () => {
    renderWithTheme(<Markdown headingAnchors={{ ids: ['title'] }}>{SOURCE}</Markdown>);
    expect(screen.queryByTestId('markdown-heading-copy-link')).toBeNull();
  });

  it('offers an Ask action per heading when the caller asks for one, and none otherwise (issue 3990)', () => {
    const onAsk = vi.fn();
    renderWithTheme(<Markdown headingAnchors={{ ids: ['title', 'usage'], onAsk }}>{SOURCE}</Markdown>);
    const usage = screen.getByRole('heading', { level: 2 });
    fireEvent.click(within(usage).getByRole('button', { name: 'Ask about this section' }));
    expect(onAsk).toHaveBeenCalledWith('usage');
  });

  it('shows no Ask action without a handler', () => {
    renderWithTheme(<Markdown headingAnchors={{ ids: ['title'] }}>{SOURCE}</Markdown>);
    expect(screen.queryByTestId('markdown-heading-ask')).toBeNull();
  });
});
