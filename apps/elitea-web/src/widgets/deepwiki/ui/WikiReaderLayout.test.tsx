/**
 * The reader's page (issue 3986): citation chips for every marker form, the
 * `# From:` code header, "Relevant source files", anchored headings with a
 * copy link, and a table of contents built from heading tokens — on the
 * fixture that filled the legacy table of contents with junk.
 */
import { ThemeProvider } from '@mui/material/styles';
import { fireEvent, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { parseWikiDocument } from '@/entities/wiki';
import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { WikiReaderLayout } from './WikiReaderLayout';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);
const SHA = '1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b';
const WIKI = { repository: 'acme/svc', provider_type: 'github', commit_hash: SHA };

/** Every marker form, and fenced code whose `#` lines a line scanner reads as headings. */
const PAGE = [
  '# Registry service',
  '',
  'The `Registry` (L45-L120) in `<code_source: src/registry.py>` keeps entries.',
  'See <code_source: src/store.py:L10-L20>, `<code_source: README.md>` and <document_source: docs/design.md:L12-L40>.',
  '',
  '## `Registry` (L24-L81)',
  '',
  '```python',
  '# From: <code_source: src/registry.py>',
  '# Registry.add (L30-L42)',
  'def add(self, item):',
  '    pass',
  '```',
  '',
  '```bash',
  '# Install',
  'pip install registry',
  '```',
  '',
  '### Storage in `<code_source: src/store.py>`',
  '',
  '#### Too deep for the rail',
  '',
  '## Usage',
].join('\n');

const linkFor = (slug: string) => `https://elitea.test/app/deepwiki/1?page=architecture%2Fregistry#${slug}`;

/** Matches the `lg` query, so the rail shows; `false` gives the menu. */
function screenWidth(wide: boolean): void {
  Object.defineProperty(window, 'matchMedia', {
    configurable: true,
    value: (query: string) => ({
      matches: wide ? query.includes('min-width') : query.includes('max-width'),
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
const scrolled: string[] = [];

beforeEach(() => {
  scrolled.length = 0;
  Element.prototype.scrollIntoView = function scrollIntoView(this: Element) {
    scrolled.push(this.id);
  };
});
afterEach(() => {
  if (originalMatchMedia === undefined) Reflect.deleteProperty(window, 'matchMedia');
  else Object.defineProperty(window, 'matchMedia', originalMatchMedia);
  vi.restoreAllMocks();
});

function show(markdown = PAGE, onSelectSlug = vi.fn<(slug: string) => void>()) {
  render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <WikiReaderLayout
        doc={parseWikiDocument(markdown)}
        wiki={WIKI}
        linkFor={linkFor}
        onSelectSlug={onSelectSlug}
        renderDiagram={(code) => <pre data-testid="diagram">{code}</pre>}
      />
    </ThemeProvider>,
  );
  return { article: screen.getByTestId('wiki-page-article'), onSelectSlug };
}

describe('citation chips', () => {
  it('draws a citation in the text as the soft plate of its chip, with no outline', () => {
    screenWidth(true);
    show(PAGE);
    const rules = Array.from(document.styleSheets)
      .flatMap((sheet) => Array.from(sheet.cssRules))
      .filter((rule): rule is CSSStyleRule => rule instanceof CSSStyleRule && /\bcite$/.test(rule.selectorText))
      .map((rule) => rule.cssText);
    const plate = rules.find((rule) => rule.includes('--el-shape-radiusSm'));
    expect(plate).toBeDefined();
    expect(plate).not.toContain('border-style');
    expect(rules.some((rule) => /--el-palette-role-signal\) 14%/.test(rule))).toBe(true);
  });

  it('renders every marker form as a chip, and none as raw text', () => {
    screenWidth(true);
    const { article } = show();
    expect(article.textContent).not.toMatch(/code_source|document_source|From:/);
    const chips = Array.from(article.querySelectorAll('cite')).map((chip) => chip.textContent);
    expect(chips).toEqual([
      'src/registry.py · L45–120 ↗',
      'src/store.py · L10–20 ↗',
      'README.md ↗',
      'docs/design.md · L12–40 ↗',
      // The H2's own range: a chip in the heading, with no file to link to.
      'L24–81',
      'src/store.py ↗',
    ]);
    const first = article.querySelector('a:has(> cite)');
    expect(first?.getAttribute('href')).toBe(`https://github.com/acme/svc/blob/${SHA}/src/registry.py#L45-L120`);
    expect(first?.getAttribute('target')).toBe('_blank');
    expect(first?.getAttribute('rel')).toBe('noopener noreferrer');
    // The cited symbol stays readable, as code, before its chip.
    expect(within(article).getAllByText('Registry', { selector: 'code' }).length).toBeGreaterThan(0);
  });

  it('lifts the code block From header into a chip in its header, with the symbol range', () => {
    screenWidth(true);
    show();
    const [python] = screen.getAllByTestId('wiki-code-block');
    expect(python).toBeDefined();
    const header = within(python as HTMLElement).getByTestId('wiki-code-source');
    expect(header).toHaveTextContent('src/registry.py · L30–42 ↗');
    expect(within(header).getByRole('link')).toHaveAttribute(
      'href',
      `https://github.com/acme/svc/blob/${SHA}/src/registry.py#L30-L42`,
    );
    const code = within(python as HTMLElement).getByText(/def add/);
    expect(code.textContent).not.toContain('From:');
    // Copy comes from `copyableCode`, once per block.
    expect(within(python as HTMLElement).getAllByTestId('markdown-copy-code')).toHaveLength(1);
  });

  it('lists the distinct cited files under the title', async () => {
    screenWidth(true);
    const user = userEvent.setup();
    show();
    const title = screen.getByTestId('wiki-page-title-block');
    expect(within(title).getByRole('heading', { level: 1 })).toHaveTextContent('Registry service');
    const toggle = within(title).getByTestId('wiki-source-files-toggle');
    expect(toggle).toHaveTextContent('Relevant source files (4)');
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    await user.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    const files = within(screen.getByTestId('wiki-source-files')).getAllByTestId('wiki-citation-chip');
    expect(files.map((chip) => chip.textContent)).toEqual([
      'src/registry.py ↗',
      'src/store.py ↗',
      'README.md ↗',
      'docs/design.md ↗',
    ]);
  });

  it('shows no source list for a page that cites nothing', () => {
    screenWidth(true);
    show('# Plain\n\nNo citations.');
    expect(screen.queryByTestId('wiki-source-files')).toBeNull();
  });
});

describe('headings and the table of contents', () => {
  it('anchors every heading with the document model slug', () => {
    screenWidth(true);
    const { article } = show();
    const ids = Array.from(article.querySelectorAll('h1, h2, h3, h4')).map((heading) => heading.id);
    expect(ids).toEqual(['registry-service', 'registry', 'storage', 'too-deep-for-the-rail', 'usage']);
  });

  it('builds the rail from heading tokens: H2 and H3, clean labels, nothing from fenced code', () => {
    screenWidth(true);
    show();
    const entries = within(screen.getByTestId('wiki-toc')).getAllByTestId('wiki-toc-entry');
    expect(entries.map((entry) => entry.textContent)).toEqual(['Registry', 'Storage', 'Usage']);
    for (const entry of entries) expect(entry.textContent).not.toMatch(/\(L\d|`|<|From:|Install/);
    expect(screen.queryByTestId('wiki-toc-menu')).toBeNull();
  });

  it('scrolls to a chosen entry and hands its slug to the link', async () => {
    screenWidth(true);
    const user = userEvent.setup();
    const { onSelectSlug } = show();
    await user.click(within(screen.getByTestId('wiki-toc')).getByText('Usage'));
    expect(scrolled).toContain('usage');
    expect(onSelectSlug).toHaveBeenCalledWith('usage');
  });

  it('marks exactly one section, the one in view, as current', () => {
    screenWidth(true);
    show();
    const current = within(screen.getByTestId('wiki-toc'))
      .getAllByTestId('wiki-toc-entry')
      .filter((entry) => entry.getAttribute('aria-current') === 'location');
    expect(current).toHaveLength(1);
  });

  it('is the "On this page" menu below 1200px', async () => {
    screenWidth(false);
    const user = userEvent.setup();
    const { onSelectSlug } = show();
    expect(screen.queryByTestId('wiki-toc')).toBeNull();
    await user.click(screen.getByTestId('wiki-toc-menu'));
    const items = await screen.findAllByTestId('wiki-toc-menu-entry');
    expect(items.map((item) => item.textContent)).toEqual(['Registry', 'Storage', 'Usage']);
    await user.click(items[1] as HTMLElement);
    expect(onSelectSlug).toHaveBeenCalledWith('storage');
  });

  it('copies a working deep link from a heading', async () => {
    screenWidth(true);
    const writeText = vi.fn(() => Promise.resolve());
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } });
    show();
    const usage = screen.getByRole('heading', { level: 2, name: /Usage/ });
    fireEvent.click(within(usage).getByTestId('markdown-heading-copy-link'));
    await vi.waitFor(() => {
      expect(writeText).toHaveBeenCalledWith(linkFor('usage'));
    });
  });
});
