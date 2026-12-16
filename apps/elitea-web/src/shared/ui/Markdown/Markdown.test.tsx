import { describe, expect, it, vi } from 'vitest';
import DOMPurify from 'dompurify';

import { OPEN_IMAGE_POLICY, type ImagePolicy } from '../lib/imagePolicy';
import { ImagePolicyProvider } from '../lib/imagePolicyContext';
import { renderWithTheme } from '../lib/testTheme';
import { Markdown } from '.';

const ALLOWLIST = (hosts: readonly string[]): ImagePolicy => ({ mode: 'allowlist', origins: [window.location.origin], hosts });

function renderWithPolicy(source: string, policy: ImagePolicy) {
  return renderWithTheme(
    <ImagePolicyProvider value={policy}>
      <Markdown>{source}</Markdown>
    </ImagePolicyProvider>,
  );
}

describe('Markdown', () => {
  it('renders a full document: heading, paragraph, and list', () => {
    const { container } = renderWithTheme(
      <Markdown>{'# Title\n\nSome **bold** text.\n\n- one\n- two'}</Markdown>,
    );
    expect(container.querySelector('h1')?.textContent).toBe('Title');
    expect(container.querySelector('strong')?.textContent).toBe('bold');
    expect(container.querySelectorAll('li')).toHaveLength(2);
  });

  it('adds no copy button to a code block by default', () => {
    const { container, queryByRole } = renderWithTheme(<Markdown>{'```ts\nconst a = 1;\n```'}</Markdown>);
    expect(queryByRole('button')).toBeNull();
    expect(container.querySelector('[data-testid="markdown-code-block"]')).toBeNull();
  });

  it('gives every code block a named copy button that copies its raw text when opted in', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    const { getAllByRole } = renderWithTheme(
      <Markdown copyableCode>{'```ts\nconst a = 1;\n```\n\ntext\n\n```\n**not bold**\n```'}</Markdown>,
    );
    const buttons = getAllByRole('button', { name: 'Copy code' });
    expect(buttons).toHaveLength(2);
    buttons[1]?.click();
    await vi.waitFor(() => {
      expect(writeText).toHaveBeenCalledExactlyOnceWith('**not bold**');
    });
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
   * rendering images inline". Both source forms the issue names render an
   * `<img>` when the image host policy lets them load (ADR-0058 E3.11b): in
   * `open` mode (no provider, the case below) and for an allowed host.
   */
  it('renders a markdown image in open mode', () => {
    const { container } = renderWithTheme(<Markdown>{'![a diagram](https://example.com/diagram.png)'}</Markdown>);
    const img = container.querySelector('img');
    expect(img).not.toBeNull();
    expect(img?.getAttribute('src')).toBe('https://example.com/diagram.png');
    expect(img?.getAttribute('alt')).toBe('a diagram');
  });

  // #1969: the image_generation tool answers one root-relative artifact link
  // per image (the worker's object_link), which chat must show inline — also
  // under an allowlist that names no host, because it is the deployment's own.
  it('renders the root-relative artifact link the image_generation tool returns', () => {
    const src = '/api/v2/artifacts/artifact/default/7/conv/generated-generate-0.png';
    const { container } = renderWithPolicy(`![generated-generate-0.png](${src})`, ALLOWLIST([]));
    const img = container.querySelector('img');
    expect(img).not.toBeNull();
    expect(img?.getAttribute('src')).toBe(src);
  });

  it('renders a literal <img> tag from an allowed host inline', () => {
    const { container } = renderWithPolicy('See: <img src="https://example.com/pic.png" alt="pic" /> above.', ALLOWLIST(['example.com']));
    const img = container.querySelector('img');
    expect(img).not.toBeNull();
    expect(img?.getAttribute('src')).toBe('https://example.com/pic.png');
  });

  describe('image host allowlist (ADR-0058 E3.11b)', () => {
    it('shows a markdown image from a host outside the list as a link labelled with its alt text', () => {
      const { container } = renderWithPolicy('![a diagram](https://evil.example.net/x.png?d=secret)', ALLOWLIST(['images.example.com']));
      expect(container.querySelector('img')).toBeNull();
      const link = container.querySelector('a');
      expect(link?.getAttribute('href')).toBe('https://evil.example.net/x.png?d=secret');
      expect(link?.textContent).toBe('a diagram');
      expect(link?.getAttribute('target')).toBe('_blank');
      expect(link?.getAttribute('rel')).toBe('noopener noreferrer');
    });

    it('shows a literal <img> from a host outside the list as a link', () => {
      const { container } = renderWithPolicy('See: <img src="https://evil.example.net/pic.png" alt="pic" /> above.', ALLOWLIST([]));
      expect(container.querySelector('img')).toBeNull();
      expect(container.querySelector('a')?.getAttribute('href')).toBe('https://evil.example.net/pic.png');
      expect(container.querySelector('a')?.textContent).toBe('pic');
    });

    it('drops a srcset candidate and a picture source from a host outside the list', () => {
      const html = [
        '<picture><source srcset="https://evil.example.net/a.webp"><img src="/local.png" alt="p"></picture>',
        '<img src="/local2.png" srcset="https://evil.example.net/b.png 2x" alt="q">',
        '<img srcset="https://evil.example.net/c.png 1x" alt="r">',
      ].join(' ');
      const { container } = renderWithPolicy(html, ALLOWLIST([]));
      expect(container.querySelector('source')).toBeNull();
      expect(container.querySelector('img[src="/local.png"]')).not.toBeNull();
      expect(container.querySelector('img[src="/local2.png"]')?.hasAttribute('srcset')).toBe(false);
      expect(container.querySelector('img:not([src])')).toBeNull();
      expect(container.querySelector('a')?.getAttribute('href')).toBe('https://evil.example.net/c.png');
      expect(container.innerHTML).not.toContain('evil.example.net/a.webp');
    });

    it('keeps the outer link of a linked image that is blocked, with the alt text inside it', () => {
      const { container } = renderWithPolicy('[![build](https://evil.example.net/badge.svg)](https://project.example.org/)', ALLOWLIST([]));
      expect(container.querySelector('img')).toBeNull();
      const links = container.querySelectorAll('a');
      expect(links).toHaveLength(1);
      expect(links[0]?.getAttribute('href')).toBe('https://project.example.org/');
      expect(links[0]?.textContent).toBe('build');
    });

    it('renders a srcset-only image whose candidates are all allowed', () => {
      const { container } = renderWithPolicy('<img srcset="/a.png 1x, /a2.png 2x" alt="s">', ALLOWLIST([]));
      expect(container.querySelector('img')?.getAttribute('srcset')).toBe('/a.png 1x, /a2.png 2x');
    });

    it('drops a srcset whose second candidate hides behind a comma with no space', () => {
      const { container } = renderWithPolicy('<img src="/ok.png" srcset="/ok.png 1x,https://evil.example.net/?q=SECRET 2x" alt="o">', ALLOWLIST([]));
      expect(container.querySelector('img[src="/ok.png"]')?.hasAttribute('srcset')).toBe(false);
      expect(container.innerHTML).not.toContain('evil.example.net');
    });

    it.each([
      ['an exact host on the list', 'https://images.example.com/a.png'],
      ['a subdomain of a *.suffix entry', 'https://a.cdn.example.com/a.png'],
      ['the deployment origin', `${window.location.origin}/a.png`],
      ['a relative address', 'a.png'],
      ['a data:image/png URI', 'data:image/png;base64,iVBORw0KGgo='],
    ])('renders %s as an image', (_name, src) => {
      const { container } = renderWithPolicy(`![x](${src})`, ALLOWLIST(['images.example.com', '*.cdn.example.com']));
      expect(container.querySelector('img')?.getAttribute('src')).toBe(src);
    });

    it('renders every image in open mode', () => {
      const { container } = renderWithPolicy(
        '![a](https://evil.example.net/a.png) <img src="https://other.example/b.png" srcset="https://other.example/c.png 2x"> <picture><source srcset="https://x.example/d.webp"><img src="/e.png"></picture>',
        OPEN_IMAGE_POLICY,
      );
      expect(container.querySelectorAll('img')).toHaveLength(3);
      expect(container.querySelector('source')).not.toBeNull();
      expect(container.querySelector('img[srcset]')).not.toBeNull();
      expect(container.querySelector('a')).toBeNull();
    });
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
