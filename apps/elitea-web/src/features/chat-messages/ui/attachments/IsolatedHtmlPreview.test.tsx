import { fireEvent, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { Attachment } from '@/entities/attachment/model/types';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetConfigForTests } from '@/shared/config/get-config';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import {
  HTML_PREVIEW_CSP,
  HTML_PREVIEW_SANDBOX,
  IsolatedHtmlPreview,
  MAX_HTML_PREVIEW_BYTES,
  buildSandboxedHtmlSrcDoc,
} from '@/shared/ui/IsolatedHtmlPreview';
import { server } from '@/test/setup';

import { HtmlPreviewModal } from './HtmlPreviewModal';
import { isHtmlAttachment, readDataUrlHtml } from './htmlPreview.helpers';
import { NormalAttachment } from './NormalAttachment';

const globals = globalThis as unknown as Record<string, unknown>;

afterEach(() => {
  delete globals['elitea_ui_config'];
  resetConfigForTests();
  resetGeneratedClient();
  vi.restoreAllMocks();
});

describe('IsolatedHtmlPreview security boundary', () => {
  it('mounts a null-origin iframe whose sandbox is strictly "allow-scripts" with no allow-same-origin, forms, popups, top-navigation, or modals', () => {
    renderWithTheme(<IsolatedHtmlPreview html="<h1>Mockup</h1><script>document.body.dataset.ran='1'</script>" title="mockup.html" />);

    const iframe = screen.getByTestId('html-preview-iframe');
    expect(iframe.tagName).toBe('IFRAME');
    expect(iframe.getAttribute('sandbox')).toBe('allow-scripts');
    expect(HTML_PREVIEW_SANDBOX).toBe('allow-scripts');
    for (const forbidden of ['allow-same-origin', 'allow-forms', 'allow-popups', 'allow-top-navigation', 'allow-modals']) {
      expect(iframe.getAttribute('sandbox')).not.toContain(forbidden);
    }
    expect(iframe.getAttribute('referrerpolicy')).toBe('no-referrer');
    expect(iframe.getAttribute('src')).toBe('/app/preview-sandbox.html');

    const postMessage = vi.fn();
    Object.defineProperty(iframe, 'contentWindow', { configurable: true, value: { postMessage } });
    fireEvent.load(iframe);
    expect(postMessage).toHaveBeenCalledTimes(1);
    const payload = postMessage.mock.calls[0]?.[0] as { type?: string; html?: string };
    expect(payload?.type).toBe('elitea-html-preview');
    const srcDoc = payload?.html ?? '';
    expect(srcDoc).toContain('<meta http-equiv="Content-Security-Policy"');
    expect(srcDoc).toContain("default-src 'none'");
    expect(srcDoc).toContain("connect-src 'none'");
    expect(srcDoc).toContain("form-action 'none'");
    expect(srcDoc).not.toContain('frame-ancestors');
    expect(srcDoc).toContain(HTML_PREVIEW_CSP);
  });

  it('rejects oversized HTML (> 2 MiB) and falls back to download-only without rendering an iframe', () => {
    const oversized = `<html><body>${'A'.repeat(MAX_HTML_PREVIEW_BYTES + 16)}</body></html>`;
    const built = buildSandboxedHtmlSrcDoc(oversized);
    expect(built.ok).toBe(false);
    if (!built.ok) expect(built.reason).toBe('size_exceeded');

    const onDownload = vi.fn();
    renderWithTheme(<IsolatedHtmlPreview html={oversized} title="huge.html" onDownload={onDownload} />);

    expect(screen.queryByTestId('html-preview-iframe')).toBeNull();
    expect(screen.getByTestId('html-preview-fallback')).toHaveTextContent(/2 MiB/);
    fireEvent.click(screen.getByTestId('html-preview-download-fallback'));
    expect(onDownload).toHaveBeenCalledTimes(1);
  });

  it('bounds data-url HTML payloads to 2 MiB before decoding', () => {
    const okData = `data:text/html;base64,${btoa('<h1>Safe</h1>')}`;
    expect(readDataUrlHtml(okData)).toEqual({ ok: true, html: '<h1>Safe</h1>' });

    const oversizedBase64 = `data:text/html;base64,${'A'.repeat(Math.ceil((MAX_HTML_PREVIEW_BYTES * 4) / 3) + 64)}`;
    expect(readDataUrlHtml(oversizedBase64)).toEqual({ ok: false, reason: 'size_exceeded' });
  });

  it('places the strict CSP meta tag ahead of any inline script or style and neutralizes preamble tricks', () => {
    expect(HTML_PREVIEW_CSP).toContain("base-uri 'none'");

    const withHead = buildSandboxedHtmlSrcDoc('<!doctype html><html><head><title>x</title></head><body><script>fetch("/")</script></body></html>');
    expect(withHead.ok).toBe(true);
    if (withHead.ok) {
      const metaPos = withHead.srcDoc.indexOf('Content-Security-Policy');
      const scriptPos = withHead.srcDoc.indexOf('<script>');
      expect(metaPos).toBeGreaterThan(-1);
      expect(metaPos).toBeLessThan(scriptPos);
    }

    const adversarialInputs = [
      '<!-- <head> --><script>alert(1)</script>',
      '<div title="<head>"><script>alert(1)</script></div>',
      '<title><head></title><script>alert(1)</script>',
      '<head data-x=">"><script>alert(1)</script></head>',
    ];
    for (const payload of adversarialInputs) {
      const built = buildSandboxedHtmlSrcDoc(payload);
      expect(built.ok).toBe(true);
      if (built.ok) {
        expect(built.srcDoc.startsWith('<!DOCTYPE html><html><head><meta http-equiv="Content-Security-Policy"')).toBe(true);
        const metaPos = built.srcDoc.indexOf('Content-Security-Policy');
        const payloadPos = built.srcDoc.indexOf(payload);
        expect(metaPos).toBeGreaterThan(-1);
        expect(payloadPos).toBeGreaterThan(metaPos);
      }
    }

    expect(buildSandboxedHtmlSrcDoc('<html>\0<body>x</body></html>')).toEqual({
      ok: false,
      reason: 'invalid',
      byteLength: 28,
    });

    const startMs = performance.now();
    const redosProbe = buildSandboxedHtmlSrcDoc(`<head${' '.repeat(60_000)}`);
    const elapsedMs = performance.now() - startMs;
    expect(elapsedMs).toBeLessThan(100);
    expect(redosProbe.ok).toBe(true);
    if (redosProbe.ok) {
      expect(redosProbe.srcDoc.startsWith('<!DOCTYPE html><html><head><meta http-equiv="Content-Security-Policy"')).toBe(true);
    }
  });
});

describe('HtmlPreviewModal and NormalAttachment wiring', () => {
  it('detects html attachments by extension or mime type', () => {
    expect(isHtmlAttachment({ item_details: { name: 'dashboard.html', filepath: '/artifacts/dashboard.html' } } as unknown as Attachment)).toBe(true);
    expect(isHtmlAttachment({ name: 'report.htm' } as unknown as Attachment)).toBe(true);
    expect(isHtmlAttachment(new File(['<p>x</p>'], 'preview', { type: 'text/html' }))).toBe(true);
    expect(isHtmlAttachment({ name: 'report.pdf' } as unknown as Attachment)).toBe(false);
  });

  it('fetches artifact-backed .html attachment and renders inside sandboxed null-origin iframe', async () => {
    globals['elitea_ui_config'] = { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
    resetConfigForTests();
    configureGeneratedClient({ baseUrl: '/api/v2' });

    server.use(
      http.get('/api/v2/artifacts/objects/p1/ui-mocks/mockup.html', () =>
        new HttpResponse('<!doctype html><html><head></head><body><main>Mockup UI</main></body></html>', {
          status: 200,
          headers: { 'Content-Type': 'text/html' },
        }),
      ),
    );

    const attachment = {
      item_details: {
        name: 'mockup.html',
        filepath: '/ui-mocks/mockup.html',
        bucket: 'ui-mocks',
        attachment_type: 'document',
      },
    } as unknown as Attachment;

    renderWithTheme(<NormalAttachment attachment={attachment} projectId="p1" />);
    const previewButton = screen.getByTestId('attachment-preview-html');
    fireEvent.click(previewButton);

    const iframe = await screen.findByTestId('html-preview-iframe');
    expect(iframe.getAttribute('sandbox')).toBe('allow-scripts');
    expect(iframe.getAttribute('src')).toBe('/app/preview-sandbox.html');
    const postMessage = vi.fn();
    Object.defineProperty(iframe, 'contentWindow', { configurable: true, value: { postMessage } });
    fireEvent.load(iframe);
    const payload = postMessage.mock.calls[0]?.[0] as { type?: string; html?: string };
    expect(payload?.type).toBe('elitea-html-preview');
    expect(payload?.html).toContain('Mockup UI');
    expect(payload?.html).toContain("connect-src 'none'");
  });

  it('toggles between Preview and read-only Code source view in HtmlPreviewModal', async () => {
    const html = '<!doctype html><html><body><h1>Interactive</h1></body></html>';
    renderWithTheme(
      <HtmlPreviewModal
        open
        onClose={vi.fn()}
        fileName="interactive.html"
        source={{ kind: 'inline', html }}
      />,
    );

    expect(await screen.findByTestId('html-preview-iframe')).toBeInTheDocument();
    expect(screen.queryByTestId('html-preview-code')).toBeNull();

    fireEvent.click(screen.getByTestId('html-preview-mode-code'));
    expect(screen.queryByTestId('html-preview-iframe')).toBeNull();
    expect(screen.getByTestId('html-preview-code')).toHaveTextContent('<h1>Interactive</h1>');

    fireEvent.click(screen.getByTestId('html-preview-mode-preview'));
    expect(screen.getByTestId('html-preview-iframe')).toBeInTheDocument();
  });

  it('falls back safely to download-only when artifact response exceeds 2 MiB', async () => {
    globals['elitea_ui_config'] = { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
    resetConfigForTests();
    configureGeneratedClient({ baseUrl: '/api/v2' });

    const oversized = `<html><body>${'X'.repeat(MAX_HTML_PREVIEW_BYTES + 128)}</body></html>`;
    server.use(
      http.get('/api/v2/artifacts/objects/p1/ui-mocks/large.html', () =>
        new HttpResponse(oversized, { status: 200, headers: { 'Content-Type': 'text/html' } }),
      ),
    );

    const onDownload = vi.fn();
    renderWithTheme(
      <HtmlPreviewModal
        open
        onClose={vi.fn()}
        fileName="large.html"
        source={{ kind: 'artifact', projectId: 'p1', bucket: 'ui-mocks', filePath: 'large.html' }}
        onDownload={onDownload}
      />,
    );

    await waitFor(() => {
      expect(screen.getByTestId('html-preview-fallback')).toBeInTheDocument();
    });
    expect(screen.queryByTestId('html-preview-iframe')).toBeNull();
  });

  it('does not refetch HtmlPreviewModal when parent re-renders with a new wrapper source object', async () => {
    globals['elitea_ui_config'] = { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
    resetConfigForTests();
    configureGeneratedClient({ baseUrl: '/api/v2' });

    let fetchCount = 0;
    server.use(
      http.get('/api/v2/artifacts/objects/p1/ui-mocks/stable.html', () => {
        fetchCount += 1;
        return new HttpResponse('<!doctype html><html><head></head><body>Stable</body></html>', {
          status: 200,
          headers: { 'Content-Type': 'text/html' },
        });
      }),
    );

    const { rerender } = renderWithTheme(
      <HtmlPreviewModal
        open
        onClose={vi.fn()}
        fileName="stable.html"
        source={{ kind: 'artifact', projectId: 'p1', bucket: 'ui-mocks', filePath: 'stable.html' }}
      />,
    );

    await screen.findByTestId('html-preview-iframe');
    expect(fetchCount).toBe(1);

    rerender(
      <HtmlPreviewModal
        open
        onClose={vi.fn()}
        fileName="stable.html"
        source={{ kind: 'artifact', projectId: 'p1', bucket: 'ui-mocks', filePath: 'stable.html' }}
      />,
    );
    await waitFor(() => expect(fetchCount).toBe(1));
  });
});
