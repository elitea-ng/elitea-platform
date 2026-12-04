import { describe, expect, it, vi } from 'vitest';
import DOMPurify from 'dompurify';

import { renderWithTheme } from '../lib/testTheme';
import { Markdown } from '.';

describe('Markdown', () => {
  it('renders a full document: heading, paragraph, and list', () => {
    const { container } = renderWithTheme(
      <Markdown>{'# Title\n\nSome **bold** text.\n\n- one\n- two'}</Markdown>,
    );
    expect(container.querySelector('h1')?.textContent).toBe('Title');
    expect(container.querySelector('strong')?.textContent).toBe('bold');
    expect(container.querySelectorAll('li')).toHaveLength(2);
  });

  it('renders an empty document as an empty container', () => {
    const { container, getByTestId } = renderWithTheme(<Markdown data-testid="md">{''}</Markdown>);
    expect(getByTestId('md').textContent).toBe('');
    expect(container).toBeInTheDocument();
  });

  // Security: a full multi-block document is the realistic shape of AI/user
  // chat content this component renders — a <script> anywhere in it must
  // never survive to the DOM regardless of which block it lands in.
  it('strips a <script> tag anywhere in a full multi-block document', () => {
    const { container } = renderWithTheme(
      <Markdown>
        {[
          '# Title',
          '',
          'A paragraph with <script>window.__pwned = 1</script> inline.',
          '',
          '- a list item',
          '',
          '| a | b |',
          '|---|---|',
          '| <script>window.__pwned2 = 1</script> | 2 |',
        ].join('\n')}
      </Markdown>,
    );
    expect(container.innerHTML).not.toContain('<script');
    expect(container.innerHTML).not.toContain('__pwned');
  });

  it('defaults renderHtml to true (literal inline HTML renders)', () => {
    const { container } = renderWithTheme(<Markdown>{'A <b>bold html</b> B'}</Markdown>);
    expect(container.querySelector('b')?.textContent).toBe('bold html');
  });

  it('drops literal HTML tree-wide when renderHtml is false', () => {
    const { container } = renderWithTheme(<Markdown renderHtml={false}>{'A <b>bold html</b> B'}</Markdown>);
    expect(container.querySelector('b')).toBeNull();
    expect(container.textContent).toContain('bold html');
  });

  /**
   * elitea_issues #4971 — "assistant returns image links using markdown
   * syntax; the markdown/HTML code is displayed as plain text instead of
   * rendering images inline". Not reproduced against this component: the
   * `image` token type is one of `Token.tsx`'s explicitly-rendered inline
   * kinds, `sanitizeMarkdownHtml`'s forbid-list never names `img`, and
   * `DefaultMarkdown.tsx` styles `'& img'` — all three only make sense if an
   * `<img>` was always meant to reach the DOM. This pins that it does, for
   * both source forms the issue names.
   */
  it('renders a markdown image', () => {
    const { container } = renderWithTheme(<Markdown>{'![a diagram](https://example.com/diagram.png)'}</Markdown>);
    const img = container.querySelector('img');
    expect(img).not.toBeNull();
    expect(img?.getAttribute('src')).toBe('https://example.com/diagram.png');
    expect(img?.getAttribute('alt')).toBe('a diagram');
  });

  // #1969: the image_generation tool answers one root-relative artifact link
  // per image (the worker's object_link), which chat must show inline.
  it('renders the root-relative artifact link the image_generation tool returns', () => {
    const src = '/api/v2/artifacts/artifact/default/7/conv/generated-generate-0.png';
    const { container } = renderWithTheme(<Markdown>{`![generated-generate-0.png](${src})`}</Markdown>);
    const img = container.querySelector('img');
    expect(img).not.toBeNull();
    expect(img?.getAttribute('src')).toBe(src);
  });

  it('renders a literal <img> tag inline', () => {
    const { container } = renderWithTheme(<Markdown>{'See: <img src="https://example.com/pic.png" alt="pic" /> above.'}</Markdown>);
    const img = container.querySelector('img');
    expect(img).not.toBeNull();
    expect(img?.getAttribute('src')).toBe('https://example.com/pic.png');
  });

  it('forwards data-testid', () => {
    const { getByTestId } = renderWithTheme(<Markdown data-testid="md-root">{'x'}</Markdown>);
    expect(getByTestId('md-root')).toBeInTheDocument();
  });

  it('merges a caller sx with its own base container styles', () => {
    const { getByTestId } = renderWithTheme(
      <Markdown
        data-testid="md-root"
        sx={{ margin: 0 }}
      >
        {'x'}
      </Markdown>,
    );
    expect(getByTestId('md-root')).toBeInTheDocument();
  });

  // Issue #625 item 1: per-word TTS highlight sync.
  describe('spokenRange', () => {
    it('is a no-op when TTS is idle (spokenRange omitted)', () => {
      const { container } = renderWithTheme(<Markdown>{'the quick brown fox'}</Markdown>);
      expect(container.querySelector('mark')).toBeNull();
    });

    it('highlights exactly the word the range names, across a paragraph boundary', () => {
      const source = 'First paragraph here.\n\nSecond paragraph word.';
      // "paragraph" inside the SECOND block — proves the offset is resolved
      // against the token it actually falls in, not always the first one.
      const start = source.indexOf('paragraph', source.indexOf('Second'));
      const { container } = renderWithTheme(
        <Markdown spokenRange={{ start, end: start + 'paragraph'.length }}>{source}</Markdown>,
      );
      const marks = container.querySelectorAll('mark');
      expect(marks).toHaveLength(1);
      expect(marks[0]?.textContent).toBe('paragraph');
    });

    it('does not highlight a token with inline formatting (bold) rather than risk splitting a tag', () => {
      const source = 'Hello **bold** world.';
      const start = source.indexOf('bold');
      const { container } = renderWithTheme(
        <Markdown spokenRange={{ start, end: start + 'bold'.length }}>{source}</Markdown>,
      );
      expect(container.querySelector('mark')).toBeNull();
      expect(container.querySelector('strong')?.textContent).toBe('bold');
    });

    it('highlights nothing when the range falls outside every token (idle-shaped range)', () => {
      const { container } = renderWithTheme(
        <Markdown spokenRange={{ start: 9999, end: 10005 }}>{'short text'}</Markdown>,
      );
      expect(container.querySelector('mark')).toBeNull();
    });
  });

  describe('streaming block memoization and XSS sanitization', () => {
    it('does not re-sanitize completed blocks while streaming tokens into the trailing 4KB+ block', () => {
      const sanitizeSpy = vi.spyOn(DOMPurify, 'sanitize');
      try {
        const completedBlocks = Array.from(
          { length: 12 },
          (_, index) => `Completed paragraph ${index} ${'x'.repeat(320)}`,
        ).join('\n\n');
        const initialDoc = `${completedBlocks}\n\nTrailing`;

        const { rerender } = renderWithTheme(<Markdown>{initialDoc}</Markdown>);
        expect(sanitizeSpy).toHaveBeenCalledTimes(13);

        sanitizeSpy.mockClear();
        for (let step = 1; step <= 8; step += 1) {
          rerender(<Markdown>{`${initialDoc} token-${step}`}</Markdown>);
        }
        // Only the single trailing live block re-parses & sanitizes per token (8 calls, not 13 * 8 = 104).
        expect(sanitizeSpy).toHaveBeenCalledTimes(8);
      } finally {
        sanitizeSpy.mockRestore();
      }
    });

    it('keeps fenced code blocks with blank lines intact instead of splitting inside the fence', () => {
      const source = 'Intro\n\n```ts\nconst a = 1;\n\nconst b = 2;\n```\n\nTrailing';
      const { container } = renderWithTheme(<Markdown>{source}</Markdown>);
      const code = container.querySelector('pre > code');
      expect(code?.textContent).toBe('const a = 1;\n\nconst b = 2;');
    });

    it('strips <script>, style="...", onerror=, and javascript: URLs in both memoized completed blocks and trailing streaming blocks', () => {
      const completedXss = [
        '# Safe Title',
        '',
        'Completed XSS: <script>window.__xssCompleted = 1</script><div style="position:fixed;inset:0;color:red">styled</div><img src="https://example.com/a.png" onerror="window.__xssImg = 1">',
        '',
        '[bad link](javascript:alert(1))',
      ].join('\n\n');

      const trailingXss =
        'Streaming XSS: <script>window.__xssLive = 1</script><span style="background:red" onclick="alert(2)">live</span><img src="x" onerror="alert(3)">';

      const { container, rerender } = renderWithTheme(
        <Markdown>{`${completedXss}\n\n${trailingXss.slice(0, 40)}`}</Markdown>,
      );
      rerender(<Markdown>{`${completedXss}\n\n${trailingXss}`}</Markdown>);

      const html = container.innerHTML;
      expect(html).not.toContain('<script');
      expect(html).not.toContain('__xss');
      expect(html).not.toContain('style=');
      expect(html).not.toContain('onerror');
      expect(html).not.toContain('onclick');
      expect(html).not.toContain('javascript:');
      expect(container.textContent).toContain('styled');
      expect(container.textContent).toContain('live');
    });
  });
});
