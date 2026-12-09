/** Maximum HTML preview payload size: 2 MiB. Oversized HTML falls back to download-only. */
export const MAX_HTML_PREVIEW_BYTES = 2 * 1024 * 1024;

/**
 * The largest payload any caller may raise the cap to. The sandbox host page
 * (`public/preview-sandbox.html`) refuses anything longer, so a caller that
 * passes a larger `maxBytes` gets the size fallback instead of a blank frame.
 */
export const MAX_HTML_PREVIEW_CEILING_BYTES = 16 * 1024 * 1024;

/**
 * Null-origin iframe sandbox value.
 * Strictly excludes `allow-same-origin`, `allow-forms`, `allow-popups`,
 * `allow-top-navigation`, and `allow-modals`.
 */
export const HTML_PREVIEW_SANDBOX = 'allow-scripts';

/**
 * Strict Content-Security-Policy injected via `<meta>` at the top of `srcDoc`.
 * Blocks all network fetches (`connect-src 'none'`), forms (`form-action 'none'`),
 * external scripts/styles/frames (`default-src 'none'`). Framing (`frame-ancestors 'self'`)
 * is enforced via the HTTP response header on `/app/preview-sandbox.html` (browsers ignore
 * `frame-ancestors` inside `<meta>` tags).
 */
export const HTML_PREVIEW_CSP =
  "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; connect-src 'none'; form-action 'none'; base-uri 'none';";

const SAFE_HEAD_PREFIX_RE =
  /^(?:﻿)?\s*(?:<!doctype\s+html\s*>\s*)?(?:<html(?:\s[^<>'"]*)?>\s*)?<head(?:\s[^<>'"]*)?>/i;

const textEncoder = new TextEncoder();

export type BuildSandboxedHtmlResult =
  | { readonly ok: true; readonly srcDoc: string; readonly byteLength: number }
  | { readonly ok: false; readonly reason: 'size_exceeded' | 'empty' | 'invalid'; readonly byteLength: number };

function escapeHtmlAttr(value: string): string {
  return value.replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
}

/**
 * Enforces the size cap (2 MiB unless the caller raises it, never above
 * `MAX_HTML_PREVIEW_CEILING_BYTES`) and prepends the strict CSP `<meta>` tag so
 * the resulting document can be safely mounted inside `<iframe sandbox="allow-scripts">`.
 */
export function buildSandboxedHtmlSrcDoc(rawHtml: string, maxBytes: number = MAX_HTML_PREVIEW_BYTES): BuildSandboxedHtmlResult {
  const limit = Math.min(maxBytes, MAX_HTML_PREVIEW_CEILING_BYTES);
  const byteLength = textEncoder.encode(rawHtml).byteLength;
  if (byteLength === 0) return { ok: false, reason: 'empty', byteLength: 0 };
  if (rawHtml.includes('\0')) return { ok: false, reason: 'invalid', byteLength };
  if (byteLength > limit) {
    return { ok: false, reason: 'size_exceeded', byteLength };
  }

  const cspMeta = `<meta http-equiv="Content-Security-Policy" content="${escapeHtmlAttr(HTML_PREVIEW_CSP)}">`;
  const headMatch = SAFE_HEAD_PREFIX_RE.exec(rawHtml);
  if (headMatch) {
    const insertAt = headMatch[0].length;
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
