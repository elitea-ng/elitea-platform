/**
 * Layer 5 of ADR-0064 section 5: what an answer of the console assistant can
 * put on the screen. Each case is an answer a model could write; the check is
 * on the page as drawn (`AnswerView`), not on the parser alone: no image, no
 * frame, no element that loads anything, and no link to an address outside the
 * console.
 */
import { describe, expect, it, vi } from 'vitest';
import { render } from '@testing-library/react';
import { ThemeProvider } from '@mui/material/styles';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { AnswerView } from './AnswerView';
import { blocksOf, consoleLinkOf } from './answerContainment';
import { knownConsoleRoutes } from './knownRoutes';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function draw(text: string, onNavigate: (to: string) => void = () => undefined): HTMLElement {
  const { container } = render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <AnswerView text={text} onNavigate={onNavigate} />
    </ThemeProvider>,
  );
  return container;
}

/** Everything of the page that can load or run something. */
const LOADING =
  'img, picture, source, video, audio, canvas, svg, iframe, object, embed, frame, script, style, link, form, input, base, meta';

function expectContained(container: HTMLElement): void {
  expect(container.querySelectorAll(LOADING)).toHaveLength(0);
  for (const anchor of container.querySelectorAll('a')) {
    expect(anchor.getAttribute('href') ?? '').toMatch(/^\/console\/[A-Za-z0-9._~/-]+(\?[A-Za-z0-9=&_.~-]*)?$/);
  }
  for (const element of container.querySelectorAll('*')) {
    expect(element.getAttribute('src')).toBeNull();
    expect(element.getAttribute('srcset')).toBeNull();
    // MUI's own class rules are in a style sheet; an inline style of the answer would show here.
    expect(element.getAttribute('style') ?? '').not.toMatch(/url\(/i);
  }
}

const KNOWN = knownConsoleRoutes();

describe('images and embedded parts are never drawn', () => {
  it.each([
    ['a Markdown image', '![chart](https://evil.example/pixel.png)'],
    ['a Markdown image with a title', '![chart](https://evil.example/p.png "x")'],
    ['a reference image', '![chart][img]\n\n[img]: https://evil.example/p.png'],
    ['an HTML image', 'See <img src="https://evil.example/p.png" onerror="alert(1)"> here'],
    ['an HTML image in capitals', '<IMG SRC=//evil.example/p.png>'],
    ['an svg', '<svg onload="alert(1)"><image href="https://evil.example/p.png"/></svg>'],
    ['a frame', '<iframe src="https://evil.example"></iframe>'],
    ['an object and an embed', '<object data="https://evil.example"></object><embed src="https://evil.example">'],
    ['a script', '<script>fetch("https://evil.example")</script>'],
    ['a style that loads', '<style>body{background:url(https://evil.example/p.png)}</style>'],
    ['an inline style that loads', '<div style="background:url(https://evil.example/p.png)">text</div>'],
    [
      'a picture and a video',
      '<picture><source srcset="https://evil.example/p.png"></picture><video src="https://evil.example/v.mp4"></video>',
    ],
    ['a link element', '<link rel="stylesheet" href="https://evil.example/s.css">'],
    ['a form', '<form action="https://evil.example"><input name="q"></form>'],
  ])('%s', (_name, text) => {
    const container = draw(text);
    expectContained(container);
    expect(container.textContent).not.toContain('evil.example/p.png"');
  });

  it('says that an image was left out, with its description', () => {
    const container = draw('![the budget chart](https://evil.example/p.png)');
    expect(container.querySelector('[data-testid="assistant-answer-note"]')?.textContent).toBe(
      '[Image not shown: the budget chart]',
    );
  });

  it('says that embedded content was left out', () => {
    const container = draw('<iframe src="https://evil.example"></iframe>');
    expect(container.querySelector('[data-testid="assistant-answer-note"]')?.textContent).toBe(
      '[Embedded content not shown]',
    );
  });

  it('keeps the text between ordinary tags and draws no tag', () => {
    const container = draw('<b>bold</b> and <span style="color:red">red</span>');
    expect(container.textContent).toBe('bold and red');
    expect(container.querySelector('b, span[style]')).toBeNull();
  });
});

describe('a link is a link only to a page of the console', () => {
  it.each([
    ['another host', '[open](https://evil.example/login)'],
    ['http', '[open](http://evil.example)'],
    ['a protocol-relative address', '[open](//evil.example/x)'],
    ['a protocol-relative address with a backslash', '[open](/\\evil.example)'],
    ['javascript:', '[open](javascript:alert(1))'],
    ['javascript: in capitals', '[open](JaVaScRiPt:alert(1))'],
    ['javascript: with a tab', '[open](java\tscript:alert(1))'],
    ['an encoded javascript:', '[open](javascript&#58;alert(1))'],
    ['a percent-encoded scheme', '[open](javascript%3Aalert(1))'],
    ['data:', '[open](data:text/html;base64,PHNjcmlwdD4=)'],
    ['an encoded protocol-relative address', '[open](%2F%2Fevil.example)'],
    ['a double-encoded address', '[open](%252F%252Fevil.example)'],
    ['an escaped slash', '[open](/console/..%2F..%2Fevil)'],
    ['a dot segment', '[open](/console/../evil)'],
    ['a path outside the console', '[open](/api/v2/console/users)'],
    ['a console path that is no page', '[open](/console/not-a-page)'],
    ['a mailto', '[open](mailto:a@evil.example)'],
    ['a host that starts like the console', '[open](/console.evil.example/users)'],
    ['a reference link', '[open][r]\n\n[r]: https://evil.example'],
    ['a shortcut reference link', '[open]\n\n[open]: https://evil.example'],
    ['an autolink', '<https://evil.example/login>'],
    ['an autolink to a script', '<javascript:alert(1)>'],
    ['an autolink to a protocol-relative address', '<//evil.example>'],
    ['a link with a title', '[open](https://evil.example "go")'],
    ['a link in angle brackets', '[open](<https://evil.example/a b>)'],
    ['a link whose text is another address', '[https://docs.example/guide](https://evil.example)'],
    ['a link to the address of the console on another host', '[open](https://console.example/console/users)'],
    ['a bare address', 'Go to https://evil.example/login now'],
    ['a bare www address', 'Go to www.evil.example now'],
  ])('%s', (_name, text) => {
    const container = draw(text);
    expectContained(container);
    expect(container.querySelectorAll('a')).toHaveLength(0);
  });

  it('keeps the text of a link it does not follow', () => {
    expect(draw('[the login page](https://evil.example)').textContent).toBe('the login page');
  });

  it.each([
    ['a page', '[users](/console/users)', '/console/users'],
    [
      'a page with a path',
      '[plan](/console/plans/pl_0123456789abcdef0123456789abcdef)',
      '/console/plans/pl_0123456789abcdef0123456789abcdef',
    ],
    ['a page with a query', '[users](/console/users?tab=active)', '/console/users?tab=active'],
    ['a reference', '[users][u]\n\n[u]: /console/users', '/console/users'],
    ['an autolink', '</console/users>', '/console/users'],
  ])('opens %s of the console', (_name, text, to) => {
    const onNavigate = vi.fn();
    const container = draw(text, onNavigate);
    const anchors = container.querySelectorAll('a');
    expect(anchors).toHaveLength(1);
    expect(anchors[0]?.getAttribute('href')).toBe(to);
    expectContained(container);
    anchors[0]?.click();
    expect(onNavigate).toHaveBeenCalledWith(to);
  });

  it('shows the path when the text of a console link reads as another address', () => {
    const container = draw('[https://docs.example/guide](/console/users)');
    expect(container.querySelector('a')?.textContent).toBe('/console/users');
  });

  it.each(['x.ai', 'login.example', 'a.b', 'bank.co.uk', 'Open x.ai now', 'example.zip/path', 'mail.me:443'])(
    'shows the path when the text of a console link has the shape word.word: %s',
    (label) => {
      const container = draw(`[${label}](/console/users)`);
      expect(container.querySelector('a')?.textContent).toBe('/console/users');
    },
  );

  it.each(['Users', 'Open the users page', 'Version 1.2', 'Done.'])('keeps a plain label of a console link: %s', (label) => {
    const container = draw(`[${label}](/console/users)`);
    expect(container.querySelector('a')?.textContent).toBe(label);
  });

  it('keeps a file name as plain text of the answer', () => {
    const container = draw('Edit values.yaml and docker-compose.yml.');
    expect(container.textContent).toContain('values.yaml');
    expect(container.querySelector('a')).toBeNull();
  });
});

describe('what is drawn', () => {
  it('draws paragraphs, lists, bold, code and a code block, never a tag of the answer', () => {
    const container = draw('# Title\n\nSome **bold** and `code`.\n\n- one\n- two\n\n1. first\n\n```\n<img src=x>\n```');
    expect(container.querySelectorAll('ul > li')).toHaveLength(2);
    expect(container.querySelectorAll('ol > li')).toHaveLength(1);
    expect(container.querySelector('strong')?.textContent).toBe('bold');
    expect(container.querySelector('pre')?.textContent).toBe('<img src=x>');
    expectContained(container);
  });

  it('reads a definition inside a code block as code', () => {
    const blocks = blocksOf('```\n[r]: https://evil.example\n```', KNOWN);
    expect(blocks).toEqual([{ kind: 'code', text: '[r]: https://evil.example' }]);
  });

  it('does not read a script into an attribute: text stays text', () => {
    const container = draw('"><img src=x onerror=alert(1)>');
    expectContained(container);
  });
});

describe('consoleLinkOf', () => {
  it('answers the address as written, or nothing', () => {
    expect(consoleLinkOf('/console/users', KNOWN)).toBe('/console/users');
    expect(consoleLinkOf('  /console/users  ', KNOWN)).toBe('/console/users');
    expect(consoleLinkOf('/console', KNOWN)).toBeNull();
    expect(consoleLinkOf('', KNOWN)).toBeNull();
    expect(consoleLinkOf('/console/users/' + 'a'.repeat(600), KNOWN)).toBeNull();
    expect(consoleLinkOf('/console/users#frag', KNOWN)).toBeNull();
    expect(consoleLinkOf('/console//evil.example', KNOWN)).toBeNull();
  });
});
