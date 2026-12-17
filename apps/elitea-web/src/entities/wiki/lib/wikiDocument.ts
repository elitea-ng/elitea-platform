/**
 * A wiki page as a document model (issue 3983): its headings, the sources it
 * cites, its blocks and its sections, from ONE `marked.lexer` pass.
 *
 * Every later reader story reads this rather than re-parsing: the reader and
 * its table of contents (W2), deep links (W1), search (W4) and chat chips.
 *
 * FENCED CODE IS NEVER SCANNED FOR HEADINGS. A `# comment` inside a code
 * block is a heading only to a line-based scanner, and that is what filled the
 * legacy table of contents with junk. The lexer tokenises a fence as code, so
 * only real headings reach `headings[]`.
 */
import { marked, type Token, type Tokens } from 'marked';

import { createSlugger } from './headingSlug';
import { cleanHeading, fileCitation, lineRange, splitCitations, type WikiCitation, type WikiTextPart } from './wikiCitations';

interface WikiHeading {
  readonly depth: number;
  /** The label a table of contents shows: no line ranges, backticks or markers. */
  readonly label: string;
  /** Unique within the page and stable across parses. */
  readonly slug: string;
  /** What the heading's own markers cited; rendered as chips, never as text. */
  readonly citations: readonly WikiCitation[];
}

type WikiBlock =
  | {
      readonly kind: 'text';
      readonly markdown: string;
      /** The same markdown cut at its citation markers, for the reader to render as chips (issue 3986). */
      readonly parts: readonly WikiTextPart[];
      /** The slugs of the headings in this block, in order: a block renders apart, its ids come from here. */
      readonly slugs: readonly string[];
    }
  | { readonly kind: 'mermaid'; readonly code: string }
  | {
      readonly kind: 'code';
      readonly lang: string;
      /** The code without its `# From:` header lines. */
      readonly code: string;
      /** The source the `# From:` header named, with the range of the line after it. */
      readonly citation?: WikiCitation;
    };

/** Text between two headings, for client-side search. */
interface WikiSection {
  /** The heading that opens the section; null for the text before the first one. */
  readonly slug: string | null;
  readonly label: string | null;
  readonly text: string;
}

interface WikiPageSource {
  readonly source: 'code' | 'document';
  readonly path: string;
}

export interface WikiDocument {
  readonly headings: readonly WikiHeading[];
  readonly citations: readonly WikiCitation[];
  readonly blocks: readonly WikiBlock[];
  /** The distinct files the page cites, in order of first citation ("Relevant source files"). */
  readonly pageSources: readonly WikiPageSource[];
  readonly sections: readonly WikiSection[];
}

/** `# From: <code_source: p>` (or `//`, `--`), optionally in backticks. */
const FROM_HEADER = /^\s*(?:#|\/\/|--)\s*From:\s*`?<(code|document)_source:\s*([^>\n]+?)\s*>`?\s*$/;
/** `# Sym (L45-L120)` on the line after the header. */
const SYMBOL_LINE = /^\s*(?:#|\/\/|--)\s*([^\s(][^()]*?)\s*\(\s*L(\d+)(?:\s*-\s*L?(\d+))?\s*\)\s*$/;

/** A fenced block's `# From:` header, lifted off the code. */
function readCodeHeader(text: string): { code: string; citation?: WikiCitation } {
  const lines = text.split('\n');
  const from = FROM_HEADER.exec(lines[0] ?? '');
  if (from === null) return { code: text };
  const symbol = SYMBOL_LINE.exec(lines[1] ?? '');
  const extra = symbol === null ? {} : { symbol: (symbol[1] ?? '').trim(), ...lineRange(symbol[2], symbol[3]) };
  const citation = fileCitation(from[1] ?? 'code', from[2] ?? '', extra);
  return { code: lines.slice(symbol === null ? 1 : 2).join('\n'), citation };
}

/** The distinct cited files, keyed by source and path; a file cited without a path is not one. */
function distinctSources(citations: readonly WikiCitation[]): WikiPageSource[] {
  const seen = new Set<string>();
  const out: WikiPageSource[] = [];
  for (const citation of citations) {
    if (citation.kind !== 'file' || citation.path === '') continue;
    const id = `${citation.source}:${citation.path}`;
    if (seen.has(id)) continue;
    seen.add(id);
    out.push({ source: citation.source, path: citation.path });
  }
  return out;
}

/** The accumulator one pass over the tokens fills. */
interface Builder {
  readonly headings: WikiHeading[];
  readonly citations: WikiCitation[];
  readonly blocks: WikiBlock[];
  readonly sections: { slug: string | null; label: string | null; text: string[] }[];
  text: string[];
  parts: WikiTextPart[];
  slugs: string[];
  readonly slug: (label: string) => string;
}

function flushText(builder: Builder): void {
  const markdown = builder.text.join('');
  if (markdown.trim() !== '') {
    builder.blocks.push({ kind: 'text', markdown, parts: mergeText(builder.parts), slugs: builder.slugs });
  }
  builder.text = [];
  builder.parts = [];
  builder.slugs = [];
}

/** Adjacent text parts joined, so a block with no markers is one part. */
function mergeText(parts: readonly WikiTextPart[]): WikiTextPart[] {
  const out: WikiTextPart[] = [];
  for (const part of parts) {
    const last = out.at(-1);
    if (part.kind === 'text' && last?.kind === 'text') out[out.length - 1] = { kind: 'text', text: last.text + part.text };
    else out.push(part);
  }
  return out;
}

/** Add one token's markdown to the open text block, cut at its markers. */
function pushText(builder: Builder, raw: string, inline: boolean): WikiTextPart[] {
  const parts = splitCitations(raw, { inline });
  builder.text.push(raw);
  builder.parts.push(...parts);
  return parts;
}

function currentSection(builder: Builder): { text: string[] } {
  const last = builder.sections.at(-1);
  if (last !== undefined) return last;
  const intro = { slug: null, label: null, text: [] as string[] };
  builder.sections.push(intro);
  return intro;
}

function addHeading(builder: Builder, token: Tokens.Heading): void {
  const { label, citations } = cleanHeading(token.text);
  const slug = builder.slug(label);
  builder.headings.push({ depth: token.depth, label, slug, citations });
  builder.citations.push(...citations);
  builder.sections.push({ slug, label, text: [] });
  builder.slugs.push(slug);
  pushText(builder, token.raw, true);
  // A page title stands alone, so the reader can put the page's sources under it.
  if (token.depth === 1) flushText(builder);
}

function addCode(builder: Builder, token: Tokens.Code): void {
  flushText(builder);
  const lang = (token.lang ?? '').trim().split(/\s+/)[0] ?? '';
  if (lang.toLowerCase() === 'mermaid') {
    builder.blocks.push({ kind: 'mermaid', code: token.text });
    return;
  }
  const { code, citation } = readCodeHeader(token.text);
  if (citation !== undefined) builder.citations.push(citation);
  builder.blocks.push(citation === undefined ? { kind: 'code', lang, code } : { kind: 'code', lang, code, citation });
  currentSection(builder).text.push(code, '\n');
}

function addToken(builder: Builder, token: Token): void {
  if (token.type === 'heading') {
    addHeading(builder, token as Tokens.Heading);
    return;
  }
  if (token.type === 'code') {
    addCode(builder, token as Tokens.Code);
    return;
  }
  const parts = pushText(builder, token.raw, false);
  for (const part of parts) if (part.kind === 'citation') builder.citations.push(part.citation);
  currentSection(builder).text.push(token.raw);
}

/** Parse one page. Pure: the same markdown always gives the same model. */
export function parseWikiDocument(markdown: string): WikiDocument {
  const builder: Builder = {
    headings: [],
    citations: [],
    blocks: [],
    sections: [],
    text: [],
    parts: [],
    slugs: [],
    slug: createSlugger(),
  };
  for (const token of marked.lexer(markdown)) addToken(builder, token);
  flushText(builder);
  return {
    headings: builder.headings,
    citations: builder.citations,
    blocks: builder.blocks,
    pageSources: distinctSources(builder.citations),
    sections: builder.sections.map((section) => ({
      slug: section.slug,
      label: section.label,
      text: section.text.join('').trim(),
    })),
  };
}
