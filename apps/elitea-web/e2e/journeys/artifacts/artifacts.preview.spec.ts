/**
 * Journey: an image and a PDF stored in a bucket preview in the artifacts
 * browser's own pane; HTML, a Word document, Mermaid and MDX each get their
 * rendered view (issues 3377, 3386, 3380, 3379). The image is an `<img>` on a blob URL (an SVG uploaded
 * without a type included: it shows only when the preview types it from the
 * file name); the PDF is drawn by pdf.js onto a `<canvas>`, one page at a
 * time, with its worker served from the app's own origin under the CSP the
 * nginx image sends.
 */
import { test, expect, type APIRequestContext, type Page } from '@playwright/test';
import JSZip from 'jszip';

import { BASE_URL } from '../../../playwright.config';

function uniqueBucket(): string {
  return `autotest-prv-${Date.now().toString(36)}${Math.floor(Math.random() * 1000)}`;
}

/** A two-page PDF: text in a non-embedded standard font and a filled rectangle. */
function twoPagePdf(): Buffer {
  const stream = 'BT /F1 24 Tf 40 100 Td (Hello PDF) Tj ET 0 0 1 rg 20 20 80 40 re f';
  const objects = [
    '<< /Type /Catalog /Pages 2 0 R >>',
    '<< /Type /Pages /Kids [3 0 R 5 0 R] /Count 2 >>',
    '<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 200] /Contents 4 0 R /Resources << /Font << /F1 6 0 R >> >> >>',
    `<< /Length ${stream.length} >>\nstream\n${stream}\nendstream`,
    '<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 200] /Contents 4 0 R /Resources << /Font << /F1 6 0 R >> >> >>',
    '<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>',
  ];
  let body = '%PDF-1.4\n';
  const offsets: number[] = [];
  objects.forEach((object, index) => {
    offsets.push(body.length);
    body += `${index + 1} 0 obj\n${object}\nendobj\n`;
  });
  const xref = body.length;
  body += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n`;
  body += offsets.map((offset) => `${String(offset).padStart(10, '0')} 00000 n \n`).join('');
  body += `trailer\n<< /Size ${objects.length + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`;
  return Buffer.from(body, 'latin1');
}

const SVG = '<svg xmlns="http://www.w3.org/2000/svg" width="40" height="20"><rect width="40" height="20" fill="#36c"/></svg>';

async function selectedProjectId(page: Page): Promise<string> {
  const id = await page.evaluate(() => localStorage.getItem('el.project.id'));
  expect(id, 'app-shell must have persisted a selected project').not.toBeNull();
  return id as string;
}

const W = 'http://schemas.openxmlformats.org/wordprocessingml/2006/main';
const PKG_RELS = 'http://schemas.openxmlformats.org/package/2006/relationships';
const OFFICE_DOCUMENT = 'http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument';

/** A one-paragraph Word document. */
async function oneParagraphDocx(text: string): Promise<Buffer> {
  const zip = new JSZip();
  zip.file(
    '[Content_Types].xml',
    '<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
      + '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>'
      + '<Default Extension="xml" ContentType="application/xml"/>'
      + '<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>'
      + '</Types>',
  );
  zip.file('_rels/.rels', `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="${PKG_RELS}"><Relationship Id="rId1" Type="${OFFICE_DOCUMENT}" Target="word/document.xml"/></Relationships>`);
  zip.file('word/document.xml', `<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="${W}"><w:body><w:p><w:r><w:t>${text}</w:t></w:r></w:p></w:body></w:document>`);
  return zip.generateAsync({ type: 'nodebuffer' });
}

type SeedFile = { readonly name: string; readonly mimeType: string; readonly buffer: Buffer };

async function seed(request: APIRequestContext, projectId: string, bucket: string, files?: readonly SeedFile[]): Promise<void> {
  const created = await request.post(`/api/v2/artifacts/buckets/${projectId}`, { data: { name: bucket } });
  expect([200, 201, 409]).toContain(created.status());
  const defaults: readonly SeedFile[] = [
    { name: 'report.pdf', mimeType: 'application/pdf', buffer: twoPagePdf() },
    { name: 'logo.svg', mimeType: 'application/octet-stream', buffer: Buffer.from(SVG) },
  ];
  for (const file of files ?? defaults) {
    const uploaded = await request.post(`/api/v2/artifacts/objects/${projectId}/${bucket}?overwrite=true`, {
      multipart: { file },
    });
    expect(uploaded.status(), await uploaded.text()).toBe(201);
  }
}

/** Settle on the app shell, not the URL: WebKit can report the URL before the shell renders. */
async function openPreview(page: Page, bucket: string, file: string): Promise<void> {
  await page.goto(`${BASE_URL}/app/artifacts?bucket=${bucket}&file=${file}`);
  await expect(page.getByTestId('sidebar-collapse-toggle')).toBeVisible({ timeout: 30_000 });
}

test('a stored PDF and SVG preview as a paged canvas and an image', async ({ page, request }) => {
  test.setTimeout(120_000);
  const bucket = uniqueBucket();
  await page.goto(BASE_URL + '/app/artifacts');
  await expect(page.getByTestId('sidebar-collapse-toggle')).toBeVisible({ timeout: 30_000 });
  const projectId = await selectedProjectId(page);
  await seed(request, projectId, bucket);

  try {
    await openPreview(page, bucket, 'report.pdf');
    const indicator = page.getByTestId('artifacts-pdf-page-indicator');
    await expect(indicator).toHaveText('Page 1 of 2', { timeout: 30_000 });
    const canvas = page.getByTestId('artifacts-pdf-canvas');
    await expect(canvas).toBeVisible();
    await expect.poll(() => canvas.evaluate((element) => (element as HTMLCanvasElement).width)).toBeGreaterThan(0);
    await expect(page.getByRole('button', { name: 'Save' })).toHaveCount(0);
    await page.getByRole('button', { name: 'Next page' }).click();
    await expect(indicator).toHaveText('Page 2 of 2');

    await openPreview(page, bucket, 'logo.svg');
    const image = page.getByRole('img', { name: 'logo.svg' });
    await expect(image).toBeVisible({ timeout: 30_000 });
    await expect.poll(() => image.evaluate((element) => (element as HTMLImageElement).naturalWidth)).toBe(40);
  } finally {
    await request.delete(`/api/v2/artifacts/buckets/${projectId}/${bucket}`);
  }
});

test('HTML, a Word document, Mermaid and MDX each open in their rendered view', async ({ page, request }) => {
  test.setTimeout(120_000);
  const bucket = uniqueBucket();
  await page.goto(BASE_URL + '/app/artifacts');
  await expect(page.getByTestId('sidebar-collapse-toggle')).toBeVisible({ timeout: 30_000 });
  const projectId = await selectedProjectId(page);
  await seed(request, projectId, bucket, [
    { name: 'page.html', mimeType: 'text/html', buffer: Buffer.from('<h1>QA5 html marker</h1><p id="out"></p><script>document.getElementById("out").textContent = "script ran"</script>') },
    { name: 'a.docx', mimeType: 'application/vnd.openxmlformats-officedocument.wordprocessingml.document', buffer: await oneParagraphDocx('QA5 docx marker') },
    { name: 'flow.mmd', mimeType: 'text/plain', buffer: Buffer.from('graph LR\n  A[Upload] --> B[Index] --> C[Search] --> D[Answer]\n') },
    { name: 'a.mdx', mimeType: 'text/plain', buffer: Buffer.from("import { Note } from './x'\n\n# Title\n\nplain mdx **bold**\n\n<Note>jsx note</Note>\n") },
  ]);

  try {
    // HTML: drawn in the null-origin sandbox, its inline script runs there.
    await openPreview(page, bucket, 'page.html');
    const htmlFrame = page.getByTestId('html-preview-iframe');
    await expect(htmlFrame).toHaveAttribute('sandbox', 'allow-scripts', { timeout: 30_000 });
    const html = page.frameLocator('[data-testid="html-preview-iframe"]');
    await expect(html.getByRole('heading', { name: 'QA5 html marker' })).toBeVisible({ timeout: 30_000 });
    await expect(html.locator('#out')).toHaveText('script ran');
    await expect(page.getByRole('button', { name: 'Copy content' })).toBeVisible();

    // DOCX: shown read-only in the same frame, no Save.
    await openPreview(page, bucket, 'a.docx');
    const docx = page.frameLocator('[data-testid="html-preview-iframe"]');
    await expect(docx.getByText('QA5 docx marker')).toBeVisible({ timeout: 30_000 });
    await expect(page.getByRole('button', { name: 'Save' })).toHaveCount(0);

    // Mermaid: the Rendered tab draws the diagram.
    await openPreview(page, bucket, 'flow.mmd');
    await expect(page.getByTestId('artifacts-mermaid-preview').locator('svg')).toBeVisible({ timeout: 30_000 });

    // MDX: Markdown with a callout; the import line is not shown.
    await openPreview(page, bucket, 'a.mdx');
    const mdx = page.getByTestId('artifacts-mdx-preview');
    await expect(mdx.getByRole('heading', { name: 'Title' })).toBeVisible({ timeout: 30_000 });
    await expect(mdx.getByRole('note')).toContainText('jsx note');
    await expect(mdx).not.toContainText('import');
  } finally {
    await request.delete(`/api/v2/artifacts/buckets/${projectId}/${bucket}`);
  }
});
