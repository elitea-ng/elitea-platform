import type { ReactNode } from 'react';
import { Text, type ImageStyle, type TextStyle } from 'react-native';
import { Renderer } from 'react-native-marked';

import { CodeBlock } from '@/features/markdown/CodeBlock';
import { CARET_MARK, InlineCaret } from '@/features/markdown/InlineCaret';
import { confirmAndOpenLink, safeLinkHost, type LinkOpener } from '@/features/markdown/links';

export interface SafeRendererOptions {
  openLink?: LinkOpener;
  allowHttp?: boolean;
  /** Style of the chip that stands in for an image. */
  chipStyle?: TextStyle;
  /** Text can be selected (the system Copy/Share menu); false when the workspace forbids sharing out. Default true. */
  selectable?: boolean;
  /**
   * An in-app link (the wiki reader's `wikipage:` citations, #3994 L9): when it answers a
   * handler for `href`, the link opens in the app through it instead of the browser rule.
   */
  internalLink?: (href: string) => (() => void) | null;
  /** Draws a `mermaid` block (the wiki reader); without it a diagram is code like any other. */
  renderDiagram?: (source: string, key: string) => ReactNode;
}

/**
 * react-native-marked renderer with the app's safety rules:
 *  - remote images are NEVER fetched (an image URL in model output is an
 *    exfiltration channel): an image renders as a text chip, which opens like
 *    a link when its URL is a safe one. This is the app's side of the image
 *    host list (ADR-0058 E3.11c): stricter than the web client's allowlist,
 *    it allows no host at all, so the platform's `markdown_image_hosts` is
 *    not read here. noImages.test.ts fails if this folder imports an image
 *    component;
 *  - links open only through `openLink` (confirm + system browser) and only
 *    for https (http in development); anything else renders as plain text;
 *  - raw HTML renders as text (the base renderer's behaviour, kept).
 */
export class SafeRenderer extends Renderer {
  private readonly openLink: LinkOpener;
  private readonly allowHttp: boolean | undefined;
  private readonly chipStyle: TextStyle | undefined;
  private readonly textSelectable: boolean;
  private readonly internalLink: SafeRendererOptions['internalLink'];
  private readonly renderDiagram: SafeRendererOptions['renderDiagram'];
  private keyCounter = 0;

  constructor(options: SafeRendererOptions = {}) {
    super({ selectable: options.selectable ?? true });
    this.textSelectable = options.selectable ?? true;
    this.openLink = options.openLink ?? confirmAndOpenLink;
    this.allowHttp = options.allowHttp;
    this.chipStyle = options.chipStyle;
    this.internalLink = options.internalLink;
    this.renderDiagram = options.renderDiagram;
  }

  private nextKey(prefix: string): string {
    this.keyCounter += 1;
    return `${prefix}-${this.keyCounter}`;
  }

  private onPressFor(href: string): (() => void) | undefined {
    const host = safeLinkHost(href, this.allowHttp);
    return host === null ? undefined : () => this.openLink(href, host);
  }

  override link(children: string | ReactNode[], href: string, styles?: TextStyle, title?: string): ReactNode {
    const inApp = this.internalLink?.(href) ?? null;
    if (inApp !== null) {
      return (
        <Text key={this.nextKey('in-app-link')} selectable={this.textSelectable} accessibilityRole="link" accessibilityLabel={title || undefined} onPress={inApp} style={styles}>
          {children}
        </Text>
      );
    }
    const onPress = this.onPressFor(href);
    if (!onPress) {
      return (
        <Text key={this.nextKey('text-link')} selectable={this.textSelectable} style={styles ? { ...styles, textDecorationLine: 'none' } : undefined}>
          {children}
        </Text>
      );
    }
    return (
      <Text
        key={this.nextKey('link')}
        selectable={this.textSelectable}
        accessibilityRole="link"
        accessibilityLabel={title || undefined}
        accessibilityHint="Opens in your browser after you confirm"
        onPress={onPress}
        style={styles}>
        {children}
      </Text>
    );
  }

  /** A fenced block: the sunken code card with its language and (share-out allowing) a copy button. */
  override code(text: string, language?: string): ReactNode {
    if (this.renderDiagram && language?.trim().toLowerCase() === 'mermaid') return this.renderDiagram(text, this.nextKey('diagram'));
    const caret = text.includes(CARET_MARK);
    return (
      <CodeBlock
        key={this.nextKey('code')}
        code={caret ? text.split(CARET_MARK).join('') : text}
        language={language?.trim() || null}
        selectable={this.textSelectable}
        caret={caret}
      />
    );
  }

  /** Plain text; the streaming caret mark becomes the inline caret (Markdown `caret`). */
  override text(text: string | ReactNode[], styles?: TextStyle): ReactNode {
    return super.text(typeof text === 'string' ? this.withCaret(text) : text, styles);
  }

  override codespan(text: string, styles?: TextStyle): ReactNode {
    if (!text.includes(CARET_MARK)) return super.codespan(text, styles);
    return super.text([super.codespan(text.split(CARET_MARK).join(''), styles), <InlineCaret key={this.nextKey('caret')} />]);
  }

  /** `text` split at the caret mark, with the inline caret in its place. */
  private withCaret(text: string): string | ReactNode[] {
    if (!text.includes(CARET_MARK)) return text;
    const parts = text.split(CARET_MARK);
    return parts.flatMap((part, index) => (index === 0 ? [part] : [<InlineCaret key={this.nextKey('caret')} />, part])).filter((p) => p !== '');
  }

  override image(uri: string, alt?: string, _style?: ImageStyle, title?: string): ReactNode {
    return this.chip(uri, alt || title || 'Image', 'image');
  }

  override linkImage(href: string, _imageUrl: string, alt?: string, _style?: ImageStyle, title?: string): ReactNode {
    return this.chip(href, alt || title || 'Image link', 'image-link');
  }

  private chip(href: string, label: string, kind: string): ReactNode {
    const onPress = this.onPressFor(href);
    const host = safeLinkHost(href, this.allowHttp);
    return (
      <Text
        key={this.nextKey(kind)}
        testID="markdown-image-chip"
        accessibilityRole={onPress ? 'link' : 'text'}
        onPress={onPress}
        style={this.chipStyle}>
        {`[${label}${host ? ` · ${host}` : ''}]`}
      </Text>
    );
  }
}
