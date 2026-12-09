import { describe, expect, it } from 'vitest';

import { mdxToSegments } from './mdxPreview';

describe('mdxToSegments (issue 3379: MDX shown as Markdown, never run)', () => {
  it('drops import and export blocks and keeps the Markdown', () => {
    const segments = mdxToSegments(
      [
        "import { Chart } from './chart'",
        "export const meta = { title: 'x' }",
        '',
        '# Title',
        '',
        'plain mdx **bold**',
      ].join('\n'),
    );
    expect(segments).toEqual([{ kind: 'markdown', markdown: '# Title\n\nplain mdx **bold**' }]);
  });

  it('drops a multi-line export up to the blank line that ends the block', () => {
    const segments = mdxToSegments(['export const data = {', "  a: fetch('/x'),", '}', '', 'after'].join('\n'));
    expect(segments).toEqual([{ kind: 'markdown', markdown: 'after' }]);
  });

  it('turns the known callout tags into callouts, one line or several', () => {
    expect(mdxToSegments('<Note>jsx note</Note>')).toEqual([{ kind: 'callout', tone: 'note', markdown: 'jsx note' }]);
    const segments = mdxToSegments(
      ['before', '<Warning title="x">', '  Be **careful**', '</Warning>', 'after'].join('\n'),
    );
    expect(segments).toEqual([
      { kind: 'markdown', markdown: 'before' },
      { kind: 'callout', tone: 'warning', markdown: 'Be **careful**' },
      { kind: 'markdown', markdown: 'after' },
    ]);
    expect(mdxToSegments('<Tip>a</Tip>\n<Caution>b</Caution>\n<Info>c</Info>').map((segment) => segment.kind === 'callout' && segment.tone)).toEqual([
      'tip',
      'caution',
      'info',
    ]);
  });

  it('shows other JSX and expressions as literal text, so nothing can run', () => {
    const [segment] = mdxToSegments('<Chart data={load()} /> and {alert(1)} and <img src=x onerror=alert(1)>');
    expect(segment).toEqual({
      kind: 'markdown',
      markdown: '&lt;Chart data={load()} /> and {alert(1)} and &lt;img src=x onerror=alert(1)>',
    });
  });

  it('keeps fenced code and inline code exactly as written', () => {
    const source = ['```tsx', "import x from 'y'", '<Note>not a callout</Note>', '```', 'Use `<Note>` here'].join('\n');
    expect(mdxToSegments(source)).toEqual([{ kind: 'markdown', markdown: source }]);
  });

  it('shows an unclosed callout as a callout with what it holds', () => {
    expect(mdxToSegments('<Info>\nstill open')).toEqual([{ kind: 'callout', tone: 'info', markdown: 'still open' }]);
  });

  it('keeps prose whose wrapped line starts with the word export or import', () => {
    const source = 'Run the job, then\nexport the results to CSV and\nimport them later.\n\nexport the report too';
    expect(mdxToSegments(source)).toEqual([{ kind: 'markdown', markdown: source }]);
  });

  it('drops a multi-line import and a side-effect import, but only at the start of a paragraph', () => {
    const source = ['import {', '  Note,', "} from './x'", '', "import './style.css'", '', 'text'].join('\n');
    expect(mdxToSegments(source)).toEqual([{ kind: 'markdown', markdown: 'text' }]);
  });

  it('keeps code inside a callout exactly as written', () => {
    const segments = mdxToSegments(['<Tip>', 'Use:', '```html', '<div class="x">', '```', '</Tip>'].join('\n'));
    expect(segments).toEqual([{ kind: 'callout', tone: 'tip', markdown: 'Use:\n```html\n<div class="x">\n```' }]);
  });

  it('keeps an indented code block as written, and escapes a tag outside it', () => {
    const source = ['<b>x</b>', '', '    <div>code</div>'].join('\n');
    expect(mdxToSegments(source)).toEqual([{ kind: 'markdown', markdown: '&lt;b>x&lt;/b>\n\n    <div>code</div>' }]);
  });

  it('shows a self-closing callout tag as text instead of opening a callout', () => {
    expect(mdxToSegments('<Note />\n\n# After')).toEqual([{ kind: 'markdown', markdown: '&lt;Note />\n\n# After' }]);
  });
});
