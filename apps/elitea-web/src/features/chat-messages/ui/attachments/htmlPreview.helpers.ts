import type { Attachment } from '@/entities/attachment/model/types';
import { getAttachmentName } from '@/entities/attachment/model/selectors';

/** Maximum HTML preview payload size: 2 MiB. Oversized HTML falls back to download-only. */
export const MAX_HTML_PREVIEW_BYTES = 2 * 1024 * 1024;

/**
 * Null-origin iframe sandbox value.
 * Strictly excludes `allow-same-origin`, `allow-forms`, `allow-popups`,
 * `allow-top-navigation`, and `allow-modals`.
 */
export const HTML_PREVIEW_SANDBOX = 'allow-scripts';

/**
 * Strict Content-Security-Policy injected via `<meta>` at the top of `srcDoc`.
 * Blocks all network fetches (`connect-src 'none'`), forms (`form-action 'none'`),
 * external scripts/styles/frames (`default-src 'none'`), and framing (`frame-ancestors 'none'`).
 */
export const HTML_PREVIEW_CSP =
  "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; connect-src 'none'; form-action 'none'; frame-ancestors 'none';";

const HTML_FILE_EXT_RE = /\.html?$/i;
const HTML_MIME_RE = /^(?:text\/html|application\/xhtml\+xml)(?:\s*;|$)/i;
const HEAD_TAG_RE = /<head(?:\s[^>]*)?>/i;
const EARLY_ACTIVE_TAG_RE = /<(?:script|link|meta|base|style|iframe|object|embed)\b/i;

const textEncoder = new TextEncoder();

export function isHtmlFileName(name: string | undefined): boolean {
  return typeof name === 'string' && HTML_FILE_EXT_RE.test(name.trim());
}

/**
 * Returns `true` when an attachment represents an `.html`/`.htm` file or `text/html` payload.
 */
export function isHtmlAttachment(attachment: Attachment | undefined): boolean {
  if (!attachment || typeof attachment === 'string') return false;
  if (attachment instanceof File) {
    return HTML_MIME_RE.test(attachment.type) || isHtmlFileName(attachment.name);
  }
  const record = attachment as unknown as Record<string, unknown>;
  const itemDetails = record['item_details'] as Record<string, unknown> | undefined;
  const mimeType =
    (typeof record['type'] === 'string' ? record['type'] : undefined) ??
    (typeof itemDetails?.['content_type'] === 'string' ? itemDetails['content_type'] : undefined) ??
    (typeof itemDetails?.['mime_type'] === 'string' ? itemDetails['mime_type'] : undefined);
  if (mimeType !== undefined && HTML_MIME_RE.test(mimeType)) return true;

  const filepath = typeof itemDetails?.['filepath'] === 'string' ? itemDetails['filepath'] : undefined;
  const itemName = typeof itemDetails?.['name'] === 'string' ? itemDetails['name'] : undefined;
  const topName = typeof record['name'] === 'string' ? record['name'] : undefined;
  return (
    isHtmlFileName(filepath) ||
    isHtmlFileName(itemName) ||
    isHtmlFileName(topName) ||
    isHtmlFileName(getAttachmentName(attachment))
  );
}

export type BuildSandboxedHtmlResult =
  | { readonly ok: true; readonly srcDoc: string; readonly byteLength: number }
  | { readonly ok: false; readonly reason: 'size_exceeded' | 'empty'; readonly byteLength: number };

function escapeHtmlAttr(value: string): string {
  return value.replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
}

/**
 * Enforces the 2 MiB size cap and prepends the strict CSP `<meta>` tag so the
 * resulting document can be safely mounted inside `<iframe sandbox="allow-scripts">`.
 */
export function buildSandboxedHtmlSrcDoc(rawHtml: string): BuildSandboxedHtmlResult {
  const byteLength = textEncoder.encode(rawHtml).byteLength;
  if (byteLength === 0) return { ok: false, reason: 'empty', byteLength: 0 };
  if (byteLength > MAX_HTML_PREVIEW_BYTES) {
    return { ok: false, reason: 'size_exceeded', byteLength };
  }

  const cspMeta = `<meta http-equiv="Content-Security-Policy" content="${escapeHtmlAttr(HTML_PREVIEW_CSP)}">`;
  const headMatch = HEAD_TAG_RE.exec(rawHtml);
  if (headMatch && !EARLY_ACTIVE_TAG_RE.test(rawHtml.slice(0, headMatch.index))) {
    const insertAt = headMatch.index + headMatch[0].length;
    return {
      ok: true,
      byteLength,
      srcDoc: `${rawHtml.slice(0, insertAt)}${cspMeta}${rawHtml.slice(insertAt)}`,
    };
  }
  return {
    ok: true,
    byteLength,
    srcDoc: `<!DOCTYPE html><html><head>${cspMeta}</head><body>${rawHtml}</body></html>`,
  };
}

export type ReadDataUrlHtmlResult =
  | { readonly ok: true; readonly html: string }
  | { readonly ok: false; readonly reason: 'size_exceeded' | 'invalid' };

/** Decodes a `data:text/html,...` or `data:text/html;base64,...` URL within the 2 MiB cap. */
export function readDataUrlHtml(dataUrl: string): ReadDataUrlHtmlResult {
  const commaIdx = dataUrl.indexOf(',');
  if (commaIdx === -1) return { ok: false, reason: 'invalid' };
  const header = dataUrl.slice(5, commaIdx);
  const body = dataUrl.slice(commaIdx + 1);
  if (!/^text\/html(?:;|$)/i.test(header)) return { ok: false, reason: 'invalid' };
  const isBase64 = /;base64(?:;|$)/i.test(header);
  if (isBase64) {
    // Base64 expands 3 bytes into 4 chars; reject clearly oversized payloads before decoding.
    const approxBytes = Math.ceil((body.length * 3) / 4);
    if (approxBytes > MAX_HTML_PREVIEW_BYTES + 4) return { ok: false, reason: 'size_exceeded' };
    try {
      const binary = atob(body);
      if (binary.length > MAX_HTML_PREVIEW_BYTES) return { ok: false, reason: 'size_exceeded' };
      const bytes = new Uint8Array(binary.length);
      for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
      return { ok: true, html: new TextDecoder().decode(bytes) };
    } catch {
      return { ok: false, reason: 'invalid' };
    }
  }
  try {
    const decoded = decodeURIComponent(body);
    if (textEncoder.encode(decoded).byteLength > MAX_HTML_PREVIEW_BYTES) {
      return { ok: false, reason: 'size_exceeded' };
    }
    return { ok: true, html: decoded };
  } catch {
    return { ok: false, reason: 'invalid' };
  }
}
