import { describe, expect, it } from 'vitest';

import { MAX_HTML_PREVIEW_BYTES, MAX_HTML_PREVIEW_CEILING_BYTES, buildSandboxedHtmlSrcDoc } from './sandboxedHtml';

describe('buildSandboxedHtmlSrcDoc size cap', () => {
  it('keeps the 2 MiB default for callers that do not raise it', () => {
    const html = 'A'.repeat(MAX_HTML_PREVIEW_BYTES + 1);
    expect(buildSandboxedHtmlSrcDoc(html)).toMatchObject({ ok: false, reason: 'size_exceeded' });
  });

  it('accepts a raised cap for a document the app built itself', () => {
    const html = 'A'.repeat(MAX_HTML_PREVIEW_BYTES + 1);
    expect(buildSandboxedHtmlSrcDoc(html, MAX_HTML_PREVIEW_CEILING_BYTES).ok).toBe(true);
  });

  it('never goes above the ceiling the sandbox host accepts', () => {
    const html = 'A'.repeat(MAX_HTML_PREVIEW_CEILING_BYTES + 1);
    expect(buildSandboxedHtmlSrcDoc(html, 64 * 1024 * 1024)).toMatchObject({ ok: false, reason: 'size_exceeded' });
  });
});
