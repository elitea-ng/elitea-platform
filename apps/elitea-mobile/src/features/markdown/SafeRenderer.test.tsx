import { fireEvent, render, screen } from '@testing-library/react-native';
import { Image, Platform, StyleSheet, type TextStyle } from 'react-native';

import { MONOSPACE_FONT, Markdown } from '@/features/markdown/Markdown';
import { safeLinkHost } from '@/features/markdown/links';

jest.mock('expo-web-browser', () => ({ openBrowserAsync: jest.fn(async () => ({})) }));

describe('safeLinkHost', () => {
  it('accepts absolute https links and returns the host', () => {
    expect(safeLinkHost('https://docs.example.com/a?b=1', false)).toBe('docs.example.com');
    expect(safeLinkHost('HTTPS://Docs.Example.com:8443/x', false)).toBe('docs.example.com:8443');
  });

  it('refuses every other scheme, relative links and control characters', () => {
    for (const href of [
      'javascript:alert(1)',
      'JavaScript:alert(1)',
      'data:text/html,<b>x</b>',
      'file:///etc/passwd',
      'elitea://connect?server=x',
      '//evil.example/x',
      '/relative',
      'https://evil.example/\nx',
      'https://user@evil.example/',
      'http://plain.example/',
    ]) {
      expect(safeLinkHost(href, false)).toBeNull();
    }
    expect(safeLinkHost('http://localhost:3000/', true)).toBe('localhost:3000');
  });
});

describe('Markdown with the SafeRenderer', () => {
  it('renders an image as a chip and never mounts an Image', async () => {
    const openLink = jest.fn();
    const getSize = jest.spyOn(Image, 'getSize').mockImplementation(() => {});
    const prefetch = jest.spyOn(Image, 'prefetch').mockImplementation(async () => true);
    await render(
      <Markdown value={'Look: ![secret chart](https://evil.example/leak.png?data=abc)'} openLink={openLink} />,
    );
    const chip = screen.getByTestId('markdown-image-chip');
    expect(chip).toHaveTextContent('[secret chart · evil.example]');
    // No element anywhere carries the image URL (no <Image source>), and nothing measured or fetched it.
    expect(JSON.stringify(screen.toJSON())).not.toContain('leak.png');
    expect(getSize).not.toHaveBeenCalled();
    expect(prefetch).not.toHaveBeenCalled();
    await fireEvent.press(chip);
    expect(openLink).toHaveBeenCalledWith('https://evil.example/leak.png?data=abc', 'evil.example');
  });

  // ADR-0058 E3.11c (issue 2385): the app never loads a remote image from
  // markdown, whatever the host. The web client's image host list
  // (E3.11b) would allow some of these hosts; the app is stricter and allows
  // none, so every one renders the chip and no image component mounts.
  describe('never loads an image, whatever the host', () => {
    const hostTypes = (node: unknown, out: string[] = []): string[] => {
      if (Array.isArray(node)) {
        node.forEach((child) => hostTypes(child, out));
      } else if (node && typeof node === 'object' && 'type' in node) {
        const element = node as { type: string; children?: unknown };
        out.push(element.type);
        hostTypes(element.children ?? null, out);
      }
      return out;
    };

    const cases: { name: string; value: string; path: string; label: string }[] = [
      { name: 'a host outside the list', value: '![chart](https://evil.example/c.png?d=1)', path: 'c.png', label: '[chart · evil.example]' },
      { name: 'a listed host', value: '![chart](https://images.example.com/listed.png)', path: 'listed.png', label: '[chart · images.example.com]' },
      { name: 'a host under a listed wildcard', value: '![chart](https://a.cdn.example.com/wild.png)', path: 'wild.png', label: '[chart · a.cdn.example.com]' },
      { name: 'the deployment origin', value: '![chart](https://elitea.example.com/api/v2/artifacts/origin.png)', path: 'origin.png', label: '[chart · elitea.example.com]' },
      { name: 'a relative path', value: '![chart](/api/v2/artifacts/relative.png)', path: 'relative.png', label: '[chart]' },
      { name: 'a data URI', value: '![chart](data:image/png;base64,iVBORw0KGgoAAAANSUhEUg)', path: 'iVBORw0KGgo', label: '[chart]' },
      {
        name: 'a reference-style image',
        value: 'See ![chart][ref].\n\n[ref]: https://evil.example/reference.png?d=1',
        path: 'reference.png',
        label: '[chart · evil.example]',
      },
      { name: 'an image inside a link', value: '[![chart](https://evil.example/inner.png)](https://docs.example.com/x)', path: 'inner.png', label: '[chart · docs.example.com]' },
    ];

    it.each(cases)('$name renders the chip and mounts no image', async ({ value, path, label }) => {
      const getSize = jest.spyOn(Image, 'getSize').mockImplementation(() => {});
      const prefetch = jest.spyOn(Image, 'prefetch').mockImplementation(async () => true);
      await render(<Markdown value={value} openLink={jest.fn()} />);
      expect(screen.getByTestId('markdown-image-chip')).toHaveTextContent(label);
      const tree = screen.toJSON();
      expect(hostTypes(tree)).not.toContain('Image');
      expect(hostTypes(tree)).not.toContain('ImageBackground');
      // No element carries the image's address: nothing can fetch it.
      expect(JSON.stringify(tree)).not.toContain(path);
      expect(getSize).not.toHaveBeenCalled();
      expect(prefetch).not.toHaveBeenCalled();
      getSize.mockRestore();
      prefetch.mockRestore();
    });

    it('keeps an HTML <img> as text, never an image', async () => {
      await render(<Markdown value={'<img src="https://images.example.com/html.png" alt="x"> and more'} openLink={jest.fn()} />);
      expect(screen.getByText(/<img src="https:\/\/images.example.com\/html.png" alt="x">/)).toBeTruthy();
      expect(screen.queryByTestId('markdown-image-chip')).toBeNull();
      expect(hostTypes(screen.toJSON())).not.toContain('Image');
    });
  });

  it('opens an https link only through the opener', async () => {
    const openLink = jest.fn();
    await render(<Markdown value={'See [the docs](https://docs.example.com/x).'} openLink={openLink} />);
    await fireEvent.press(screen.getByText('the docs'));
    expect(openLink).toHaveBeenCalledWith('https://docs.example.com/x', 'docs.example.com');
  });

  it('makes a javascript: link inert', async () => {
    const openLink = jest.fn();
    await render(<Markdown value={'[click me](javascript:alert(1))'} openLink={openLink} />);
    const node = screen.getByText('click me');
    expect(node.props.onPress).toBeUndefined();
    await fireEvent.press(node);
    expect(openLink).not.toHaveBeenCalled();
  });

  it('keeps raw HTML as text', async () => {
    await render(<Markdown value={'<img src="https://evil.example/x.png"> <b>bold?</b>'} openLink={jest.fn()} />);
    expect(screen.getByText(/<img src="https:\/\/evil.example\/x.png">/)).toBeTruthy();
  });

  it('renders ordinary markdown', async () => {
    await render(<Markdown value={'# Title\n\nSome **bold** text.\n\n- one\n- two'} openLink={jest.fn()} />);
    expect(screen.getByText('Title')).toBeTruthy();
    expect(screen.getByText('bold')).toBeTruthy();
    expect(screen.getByText('two')).toBeTruthy();
  });

  // DEF-6 (mobile E2E): inline code rendered in italic proportional type
  // (react-native-marked's default codespan style), not monospace.
  it('renders inline and block code in an upright monospace face', async () => {
    await render(<Markdown value={'Hello **bold** and `code`\n\n```\nblock()\n```'} openLink={jest.fn()} />);
    for (const text of ['code', 'block()']) {
      const style = StyleSheet.flatten(screen.getByText(text).props.style) as TextStyle;
      expect(style.fontFamily).toBe(MONOSPACE_FONT);
      expect(style.fontStyle ?? 'normal').toBe('normal');
    }
    expect(MONOSPACE_FONT).toBe(Platform.select({ ios: 'Menlo', default: 'monospace' }));
  });
});
