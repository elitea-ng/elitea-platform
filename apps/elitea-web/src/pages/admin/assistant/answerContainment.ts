/**
 * What an answer of the console assistant may show (ADR-0064 section 5, layer
 * 5; issue 3831).
 *
 * The answer is text a model wrote, and a model can be led by what it read. So
 * the panel never turns that text into markup: it is read into a short list of
 * known parts (paragraphs, lists, code, bold, plain text, and links that stay
 * inside the console) and everything else is shown as plain text or left out.
 * Nothing here cleans a string; each part that can reach the screen is named
 * below, and a part that is not named does not exist.
 *
 *  - No raw HTML: a tag is never an element. An image or an embedded part
 *    (`img`, `svg`, `iframe`, ...) is replaced by a short note, any other tag
 *    is left out and its text stays.
 *  - No image: a Markdown image is replaced by a note and is never requested.
 *  - A link is a link only when its address is a path of the console itself
 *    (`consoleLinkOf`). Any other address (another host, a scheme, a
 *    protocol-relative `//host`, an encoded or escaped form) makes the link text
 *    plain text; the address is not shown as a link.
 */
import { CONSOLE_BASE_PATH } from '@/shared/config/consoleBase';

export type Inline =
  | { readonly kind: 'text'; readonly text: string }
  | { readonly kind: 'code'; readonly text: string }
  | { readonly kind: 'strong'; readonly text: string }
  | { readonly kind: 'link'; readonly label: string; readonly to: string }
  | { readonly kind: 'image'; readonly alt: string }
  | { readonly kind: 'embedded' };

export type Block =
  | { readonly kind: 'paragraph'; readonly inlines: readonly Inline[] }
  | { readonly kind: 'heading'; readonly inlines: readonly Inline[] }
  | { readonly kind: 'list'; readonly ordered: boolean; readonly items: readonly (readonly Inline[])[] }
  | { readonly kind: 'code'; readonly text: string };

/** The console's own routes an answer may link to: its first path segment. */
export type KnownRoutes = ReadonlySet<string>;

/**
 * A path of the console, as written: `/console/<known>/...`, only letters,
 * digits and `. _ ~ -` in the segments, and an optional plain query. Anything
 * else fails, so there is no decoding and no encoded form to read: `%`, `\`,
 * `:`, `&#`, spaces, control characters and a second slash all fail here.
 */
const CONSOLE_PATH = /^\/([A-Za-z0-9._~-]+)((?:\/[A-Za-z0-9._~-]+)*)\/?(\?[A-Za-z0-9=&_.~-]*)?$/;

/** The address when it stays inside the console, else `null`. */
export function consoleLinkOf(raw: string, known: KnownRoutes): string | null {
  const address = raw.trim();
  if (address.length === 0 || address.length > 512) return null;
  const match = CONSOLE_PATH.exec(address);
  if (match === null) return null;
  const [, first = '', rest = ''] = match;
  if (`/${first}` !== CONSOLE_BASE_PATH) {
    return null;
  }
  const segments = rest.split('/').filter((segment) => segment !== '');
  if (segments.some((segment) => segment === '.' || segment === '..')) return null;
  const route = segments[0];
  if (route === undefined || !known.has(route)) return null;
  return address;
}

/**
 * Text that reads as an address of its own: a scheme, `//`, `www.`, or any word
 * that has the shape `word.word` (letters after its last dot, no space), at any
 * ending. A link label that does is replaced by the real path.
 */
const ADDRESS_WORD = /^\S*[A-Za-z0-9]\.[A-Za-z][A-Za-z0-9-]*[/:?#]?\S*$/;

function looksLikeAddress(label: string): boolean {
  return /:\/\/|^\/\/|www\./i.test(label) || label.split(/\s+/).some((word) => ADDRESS_WORD.test(word));
}

const IMAGE_TAGS = new Set(['img', 'svg', 'picture', 'image', 'video', 'canvas', 'source']);
const EMBEDDED_TAGS = new Set([
  'iframe',
  'object',
  'embed',
  'frame',
  'frameset',
  'script',
  'style',
  'link',
  'audio',
  'form',
  'input',
  'base',
  'meta',
]);

/** `<img ...>`, `</p>`, `<!-- -->`: a tag, never an element. */
const TAG = /^<\/?([A-Za-z][A-Za-z0-9-]*)(?:\s[^>]*)?\/?>|^<!--[\s\S]*?-->|^<![A-Za-z][^>]*>/;
const AUTOLINK = /^<([A-Za-z][A-Za-z0-9+.-]*:[^\s<>]*|\/\/[^\s<>]*|\/[^\s<>]*)>/;
const IMAGE = /^!\[([^\]]*)\]\((?:[^()\s]|\([^()]*\))*(?:\s+"[^"]*")?\)|^!\[([^\]]*)\]\[[^\]]*\]|^!\[([^\]]*)\]/;
const LINK = /^\[((?:[^\]\\]|\\.)*)\]\(\s*<?([^()\s>]*(?:\([^()]*\)[^()\s>]*)*)>?(?:\s+"[^"]*")?\s*\)/;
const REFERENCE = /^\[((?:[^\]\\]|\\.)*)\]\[([^\]]*)\]/;
const SHORTCUT = /^\[((?:[^\]\\]|\\.)+)\]/;
const CODE = /^`([^`]+)`/;
const STRONG = /^(\*\*|__)(?=\S)([\s\S]*?\S)\1/;
const DEFINITION = /^ {0,3}\[([^\]]+)\]:\s*<?(\S+?)>?(?:\s+(?:"[^"]*"|'[^']*'|\([^)]*\)))?\s*$/;

function pushText(into: Inline[], text: string): void {
  if (text === '') return;
  const last = into[into.length - 1];
  if (last !== undefined && last.kind === 'text') into[into.length - 1] = { kind: 'text', text: last.text + text };
  else into.push({ kind: 'text', text });
}

function unescape(text: string): string {
  return text.replace(/\\([\\`*_{}[\]()#+\-.!<>])/g, '$1');
}

/** A link whose address stays in the console is a link; any other is its text. */
function linkOrText(label: string, address: string | undefined, known: KnownRoutes): Inline {
  const to = address === undefined ? null : consoleLinkOf(address, known);
  if (to === null) return { kind: 'text', text: unescape(label) };
  // A label that looks like another address would say one place and go to another: the path is the label then.
  const shown = unescape(label);
  return { kind: 'link', label: looksLikeAddress(shown) ? to : shown, to };
}

interface Found {
  readonly parts: readonly Inline[];
  readonly length: number;
}

interface Context {
  readonly references: ReadonlyMap<string, string>;
  readonly known: KnownRoutes;
}

type Matcher = (rest: string, context: Context) => Found | null;

const matchImage: Matcher = (rest) => {
  const image = IMAGE.exec(rest);
  return image === null
    ? null
    : { parts: [{ kind: 'image', alt: unescape(image[1] ?? image[2] ?? image[3] ?? '') }], length: image[0].length };
};

const matchCode: Matcher = (rest) => {
  const code = CODE.exec(rest);
  return code === null ? null : { parts: [{ kind: 'code', text: code[1] ?? '' }], length: code[0].length };
};

const matchStrong: Matcher = (rest) => {
  const strong = STRONG.exec(rest);
  return strong === null ? null : { parts: [{ kind: 'strong', text: strong[2] ?? '' }], length: strong[0].length };
};

const matchLink: Matcher = (rest, { known }) => {
  const link = LINK.exec(rest);
  return link === null ? null : { parts: [linkOrText(link[1] ?? '', link[2], known)], length: link[0].length };
};

const matchReference: Matcher = (rest, { references, known }) => {
  const reference = REFERENCE.exec(rest);
  if (reference === null) return null;
  const label = reference[1] ?? '';
  const key = (reference[2] === '' ? label : (reference[2] ?? '')).toLowerCase();
  return { parts: [linkOrText(label, references.get(key), known)], length: reference[0].length };
};

const matchAutolink: Matcher = (rest, { known }) => {
  const auto = AUTOLINK.exec(rest);
  return auto === null ? null : { parts: [linkOrText(auto[1] ?? '', auto[1], known)], length: auto[0].length };
};

const matchTag: Matcher = (rest) => {
  const tag = TAG.exec(rest);
  if (tag === null) return null;
  const name = (tag[1] ?? '').toLowerCase();
  if (IMAGE_TAGS.has(name)) return { parts: [{ kind: 'image', alt: '' }], length: tag[0].length };
  if (EMBEDDED_TAGS.has(name)) return { parts: [{ kind: 'embedded' }], length: tag[0].length };
  return { parts: [], length: tag[0].length };
};

const matchShortcut: Matcher = (rest, { references, known }) => {
  const shortcut = SHORTCUT.exec(rest);
  const key = (shortcut?.[1] ?? '').toLowerCase();
  return shortcut === null || !references.has(key)
    ? null
    : { parts: [linkOrText(shortcut[1] ?? '', references.get(key), known)], length: shortcut[0].length };
};

/** In this order: an image before a link (`![` before `[`), a tag before an autolink (`</b>` is a tag, `</console/users>` is not). */
const MATCHERS: readonly Matcher[] = [
  matchImage,
  matchCode,
  matchStrong,
  matchLink,
  matchReference,
  matchTag,
  matchAutolink,
  matchShortcut,
];

function inlineAt(rest: string, context: Context): Found | null {
  for (const matcher of MATCHERS) {
    const found = matcher(rest, context);
    if (found !== null) return found;
  }
  return null;
}

const STARTS = new Set(['<', '[', '!', '`', '*', '_']);

/** One line or paragraph of text into its parts. */
function inlinesOf(
  text: string,
  references: ReadonlyMap<string, string>,
  known: KnownRoutes,
): readonly Inline[] {
  const out: Inline[] = [];
  const context: Context = { references, known };
  let index = 0;
  while (index < text.length) {
    const rest = text.slice(index);
    const char = rest[0] ?? '';
    const found = STARTS.has(char) ? inlineAt(rest, context) : null;
    if (found === null) {
      pushText(out, char);
      index += 1;
      continue;
    }
    for (const part of found.parts) {
      if (part.kind === 'text') pushText(out, part.text);
      else out.push(part);
    }
    index += found.length;
  }
  return out;
}

const FENCE = /^ {0,3}(```|~~~)/;
const LIST_ITEM = /^ {0,3}(?:([-*+])|(\d{1,9})[.)])\s+(.*)$/;
const HEADING = /^ {0,3}#{1,6}\s+(.*?)\s*#*\s*$/;

/** The reference definitions of an answer, and its lines without them (inside a fence a definition is code). */
function withoutDefinitions(answer: string): {
  readonly lines: readonly string[];
  readonly references: ReadonlyMap<string, string>;
} {
  const references = new Map<string, string>();
  const lines: string[] = [];
  let fenced = false;
  for (const line of answer.replace(/\r\n?/g, '\n').split('\n')) {
    if (FENCE.test(line)) fenced = !fenced;
    const definition = fenced ? null : DEFINITION.exec(line);
    if (definition === null) lines.push(line);
    else references.set((definition[1] ?? '').toLowerCase(), definition[2] ?? '');
  }
  return { lines, references };
}

/** Collects lines into blocks; a paragraph and a list stay open until a line closes them. */
class BlockBuilder {
  readonly blocks: Block[] = [];
  private paragraph: string[] = [];
  private list: { readonly ordered: boolean; readonly items: (readonly Inline[])[] } | null = null;

  private readonly references: ReadonlyMap<string, string>;
  private readonly known: KnownRoutes;

  constructor(references: ReadonlyMap<string, string>, known: KnownRoutes) {
    this.references = references;
    this.known = known;
  }

  private inlines(text: string): readonly Inline[] {
    return inlinesOf(text, this.references, this.known);
  }

  flush(): void {
    if (this.paragraph.length > 0)
      this.blocks.push({ kind: 'paragraph', inlines: this.inlines(this.paragraph.join('\n')) });
    this.paragraph = [];
  }

  endList(): void {
    if (this.list !== null) this.blocks.push({ kind: 'list', ordered: this.list.ordered, items: this.list.items });
    this.list = null;
  }

  close(): void {
    this.flush();
    this.endList();
  }

  code(text: string): void {
    this.close();
    this.blocks.push({ kind: 'code', text });
  }

  heading(text: string): void {
    this.close();
    this.blocks.push({ kind: 'heading', inlines: this.inlines(text) });
  }

  item(ordered: boolean, text: string): void {
    this.flush();
    if (this.list !== null && this.list.ordered !== ordered) this.endList();
    this.list ??= { ordered, items: [] };
    this.list.items.push(this.inlines(text));
  }

  /** One line outside a fence: a list item, a blank line, a heading or a line of a paragraph. */
  line(text: string): void {
    const item = LIST_ITEM.exec(text);
    const heading = HEADING.exec(text);
    if (item !== null) this.item(item[1] === undefined, item[3] ?? '');
    else if (text.trim() === '') this.close();
    else if (heading !== null) this.heading(heading[1] ?? '');
    else {
      this.endList();
      this.paragraph.push(text);
    }
  }
}

/** The text of an answer into blocks. A reference definition is read, never shown. */
export function blocksOf(answer: string, known: KnownRoutes): readonly Block[] {
  const { lines, references } = withoutDefinitions(answer);
  const builder = new BlockBuilder(references, known);
  for (let at = 0; at < lines.length; at += 1) {
    const line = lines[at] ?? '';
    if (!FENCE.test(line)) {
      builder.line(line);
      continue;
    }
    const body: string[] = [];
    for (at += 1; at < lines.length && !FENCE.test(lines[at] ?? ''); at += 1) body.push(lines[at] ?? '');
    builder.code(body.join('\n'));
  }
  builder.close();
  return builder.blocks;
}
