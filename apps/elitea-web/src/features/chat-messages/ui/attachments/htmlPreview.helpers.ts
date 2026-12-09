import type { Attachment } from '@/entities/attachment/model/types';
import { getAttachmentName } from '@/entities/attachment/model/selectors';
import { MAX_HTML_PREVIEW_BYTES } from '@/shared/ui/IsolatedHtmlPreview';

const HTML_FILE_EXT_RE = /\.html?$/i;
const HTML_MIME_RE = /^(?:text\/html|application\/xhtml\+xml)(?:\s*;|$)/i;
const SAFE_HTML_BLOB_MIME_RE = /^(?:text\/html|application\/xhtml\+xml|text\/plain|application\/octet-stream)(?:\s*;|$)/i;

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

export function isSupportedHtmlBlob(blob: Blob): boolean {
  const mime = blob.type.trim();
  return mime === '' || SAFE_HTML_BLOB_MIME_RE.test(mime);
}

export type ReadDataUrlHtmlResult =
  | { readonly ok: true; readonly html: string }
  | { readonly ok: false; readonly reason: 'size_exceeded' | 'invalid' };

/** Decodes a `data:text/html,...` or `data:text/html;base64,...` URL within the 2 MiB cap. */
export function readDataUrlHtml(dataUrl: string): ReadDataUrlHtmlResult {
  if (!dataUrl.slice(0, 5).toLowerCase().startsWith('data:')) return { ok: false, reason: 'invalid' };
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
      const decoded = new TextDecoder().decode(bytes);
      return decoded.includes('\0') ? { ok: false, reason: 'invalid' } : { ok: true, html: decoded };
    } catch {
      return { ok: false, reason: 'invalid' };
    }
  }
  try {
    const decoded = decodeURIComponent(body);
    if (decoded.includes('\0')) return { ok: false, reason: 'invalid' };
    if (textEncoder.encode(decoded).byteLength > MAX_HTML_PREVIEW_BYTES) {
      return { ok: false, reason: 'size_exceeded' };
    }
    return { ok: true, html: decoded };
  } catch {
    return { ok: false, reason: 'invalid' };
  }
}
