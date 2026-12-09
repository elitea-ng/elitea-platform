/**
 * A view-only DOCX preview (issue 3386, owner decision 2026-12-09): the
 * document is turned into a static HTML page that the Artifacts preview shows
 * in the same null-origin sandboxed frame as an HTML file (`IsolatedHtmlPreview`).
 * Nothing is edited and nothing is saved back.
 *
 * `docx-preview` (Apache-2.0, one dependency, jszip, already in the tree) is
 * loaded on demand, so it never reaches the route bundle. It parses the zip and
 * builds the page as DOM nodes; this module serialises them to a string:
 *
 *  - `renderAltChunks: false`: an altChunk is embedded raw HTML that the
 *    library would mount as an `<iframe srcdoc>`; it is not rendered at all.
 *  - `useBase64URL: true`: images and fonts become `data:` URLs, the only
 *    sources the frame's policy allows. Nothing is fetched from the network.
 *  - Comments and tracked changes are off, so the library needs no live
 *    `Range`/highlight state in the app document.
 *  - Link targets other than http(s), mailto and in-document anchors are
 *    removed. A link the user clicks still cannot leave the sandbox: the frame
 *    has no popups and no top navigation.
 *  - The page carries its own `script-src 'none'` policy on top of the frame's
 *    (browsers enforce both), and style text cannot close its `<style>`
 *    element, so no script runs in a DOCX preview at all.
 *
 * Size is bounded twice, so a small but highly compressed file cannot stall
 * the tab or overflow the frame: the zip's declared uncompressed size is
 * checked before anything is inflated, and the finished page against the
 * sandbox frame's ceiling. Either refusal is a `DocxTooLargeError`.
 *
 * Word macros are never run: a `.docx` holds no VBA, and a macro-enabled file
 * (`.docm`) is not this kind.
 */

import { MAX_HTML_PREVIEW_CEILING_BYTES } from '@/shared/ui/IsolatedHtmlPreview';

/** Inflated size the parser may work through: well above any real 10 MB document, far below a zip bomb. */
const MAX_DOCX_UNCOMPRESSED_BYTES = 64 * 1024 * 1024;

/** The document is too large to show in the preview: the zip inflates past its cap, or the page past the frame's. */
export class DocxTooLargeError extends Error {
  constructor() {
    super('The Word document is too large to preview.');
    this.name = 'DocxTooLargeError';
  }
}

const SAFE_HREF_RE = /^(?:https?:|mailto:|#)/i;

/** Enforced together with the sandbox frame's own policy: a DOCX page runs no script. */
const DOCX_PAGE_CSP_META = `<meta http-equiv="Content-Security-Policy" content="script-src 'none'">`;

const DOCX_RENDER_OPTIONS = {
  inWrapper: true,
  ignoreLastRenderedPageBreak: true,
  renderAltChunks: false,
  renderComments: false,
  renderChanges: false,
  useBase64URL: true,
  experimental: false,
} as const;

function stripUnsafeLinks(root: Element): void {
  for (const anchor of root.querySelectorAll('a[href]')) {
    const href = anchor.getAttribute('href') ?? '';
    if (!SAFE_HREF_RE.test(href.trim())) anchor.removeAttribute('href');
  }
}

/** Style text is raw text when serialised: keep it from closing its own element. */
function neutraliseStyleText(root: Element): void {
  for (const style of root.querySelectorAll('style')) {
    style.textContent = (style.textContent ?? '').replaceAll('</', '<\\/');
  }
}

/**
 * The sum of the zip entries' declared uncompressed sizes, read from the
 * central directory without inflating anything. JSZip keeps it on each entry's
 * `_data`; an entry without it counts as 0 and the page-size check still holds.
 */
async function declaredUncompressedBytes(data: Blob): Promise<number> {
  const { default: JSZip } = await import('jszip');
  const zip = await JSZip.loadAsync(data);
  let total = 0;
  for (const entry of Object.values(zip.files)) {
    const size = (entry as unknown as { readonly _data?: { readonly uncompressedSize?: unknown } })._data?.uncompressedSize;
    if (typeof size === 'number') total += size;
  }
  return total;
}

const textEncoder = new TextEncoder();

/** Renders a `.docx` file's bytes to a standalone HTML document string. */
export async function renderDocxToHtml(data: Blob): Promise<string> {
  if ((await declaredUncompressedBytes(data)) > MAX_DOCX_UNCOMPRESSED_BYTES) throw new DocxTooLargeError();
  const docx = await import('docx-preview');
  const parsed: unknown = await docx.parseAsync(data, DOCX_RENDER_OPTIONS);
  const nodes = await docx.renderDocument(parsed, DOCX_RENDER_OPTIONS);
  const head = document.createElement('div');
  const body = document.createElement('div');
  for (const node of nodes) (node.nodeName === 'STYLE' ? head : body).append(node);
  neutraliseStyleText(head);
  neutraliseStyleText(body);
  stripUnsafeLinks(body);
  const page = `<!DOCTYPE html><html><head><meta charset="utf-8">${DOCX_PAGE_CSP_META}${head.innerHTML}</head><body>${body.innerHTML}</body></html>`;
  // Leaves room for the frame's own CSP meta, which IsolatedHtmlPreview adds.
  if (textEncoder.encode(page).byteLength > MAX_HTML_PREVIEW_CEILING_BYTES - 1024) throw new DocxTooLargeError();
  return page;
}
