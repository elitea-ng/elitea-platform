import { describe, expect, it } from 'vitest';

import { R, docxFixture, paragraph } from '../__tests__/docxFixture';
import { DocxTooLargeError, renderDocxToHtml } from './docxPreview';

describe('renderDocxToHtml (issue 3386: view-only DOCX preview)', () => {
  it('renders the text of the document into a standalone page', async () => {
    const html = await renderDocxToHtml(await docxFixture(paragraph('QA5 docx marker')));
    expect(html.startsWith('<!DOCTYPE html><html><head>')).toBe(true);
    const page = new DOMParser().parseFromString(html, 'text/html');
    expect(page.body.textContent).toContain('QA5 docx marker');
  });

  it('carries a script-src none policy, renders no alt chunk frame and keeps only safe link targets', async () => {
    const body = [
      `<w:p><w:hyperlink r:id="rIdSafe"><w:r><w:t>safe</w:t></w:r></w:hyperlink></w:p>`,
      `<w:p><w:hyperlink r:id="rIdScript"><w:r><w:t>script</w:t></w:r></w:hyperlink></w:p>`,
      '<w:altChunk r:id="rIdChunk"/>',
    ].join('');
    const rels = [
      `<Relationship Id="rIdSafe" Type="${R}/hyperlink" Target="https://example.com/a" TargetMode="External"/>`,
      `<Relationship Id="rIdScript" Type="${R}/hyperlink" Target="javascript:alert(1)" TargetMode="External"/>`,
      `<Relationship Id="rIdChunk" Type="${R}/aFChunk" Target="chunk.html"/>`,
    ].join('');
    const html = await renderDocxToHtml(await docxFixture(body, rels));
    expect(html).toContain(`<meta http-equiv="Content-Security-Policy" content="script-src 'none'">`);
    const page = new DOMParser().parseFromString(html, 'text/html');
    expect(page.querySelector('iframe')).toBeNull();
    expect(page.querySelector('script')).toBeNull();
    const links = [...page.querySelectorAll('a')];
    expect(links.find((link) => link.textContent === 'safe')?.getAttribute('href')).toBe('https://example.com/a');
    expect(links.find((link) => link.textContent === 'script')?.hasAttribute('href')).toBe(false);
  });

  it('refuses a small file that inflates past the cap before parsing it', async () => {
    const bomb = await docxFixture(paragraph('x'), '', 65 * 1024 * 1024);
    expect(bomb.size).toBeLessThan(1024 * 1024);
    await expect(renderDocxToHtml(bomb)).rejects.toBeInstanceOf(DocxTooLargeError);
  }, 60_000);

  it('rejects bytes that are not a Word document', async () => {
    await expect(renderDocxToHtml(new Blob(['not a zip']))).rejects.toThrow();
  });
});
