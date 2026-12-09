import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';

import * as isolatedHtmlPreview from '@/shared/ui/IsolatedHtmlPreview';
import * as mermaidDiagram from '@/shared/ui/MermaidDiagram';

import { docxFixture, paragraph } from '../__tests__/docxFixture';
import * as docxPreview from '../lib/docxPreview';
import { renderWithProviders } from '../__tests__/testUtils';
import { ArtifactPreviewContent } from './ArtifactPreviewContent';

afterEach(() => {
  vi.restoreAllMocks();
});

const baseProps = {
  filename: 'file.txt',
  content: 'hello',
  mode: 'rendered' as const,
  onChange: vi.fn(),
  onDownload: vi.fn(),
};

describe('ArtifactPreviewContent', () => {
  it('renders Markdown and data tables', () => {
    const { rerender } = renderWithProviders(
      <ArtifactPreviewContent
        {...baseProps}
        filename="readme.md"
        kind="markdown"
        content="# Hello"
      />,
    );
    expect(screen.getByRole('heading', { name: 'Hello' })).toBeInTheDocument();
    rerender(
      <ArtifactPreviewContent
        {...baseProps}
        filename="table.csv"
        kind="csv"
        content={'name,age\nAda,36'}
      />,
    );
    expect(screen.getByText('Ada')).toBeInTheDocument();
    expect(screen.getByText('36')).toBeInTheDocument();
  });

  it('draws Mermaid in the Rendered view with the shared diagram component, not a source notice (issue 3380)', () => {
    vi.spyOn(mermaidDiagram, 'MermaidDiagram').mockImplementation((({ code }: { readonly code: string }) => (
      <div data-testid="mermaid-diagram-stub">{code}</div>
    )) as never);
    const source = 'graph LR\n  A[Upload] --> B[Index] --> C[Search] --> D[Answer]';
    const { rerender } = renderWithProviders(
      <ArtifactPreviewContent
        {...baseProps}
        filename="flow.mmd"
        kind="mermaid"
        content={source}
      />,
    );
    expect(screen.getByTestId('mermaid-diagram-stub').textContent).toBe(source);
    expect(screen.queryByText(/Live Mermaid rendering/)).not.toBeInTheDocument();
    // An edit made in Code mode is what Rendered draws next.
    rerender(
      <ArtifactPreviewContent
        {...baseProps}
        filename="flow.mmd"
        kind="mermaid"
        content="graph TD; X-->Y"
      />,
    );
    expect(screen.getByTestId('mermaid-diagram-stub')).toHaveTextContent('graph TD; X-->Y');
  });

  it('shows image states', () => {
    const { rerender } = renderWithProviders(
      <ArtifactPreviewContent
        {...baseProps}
        filename="image.png"
        kind="image"
        imageUrl="blob:image"
      />,
    );
    expect(screen.getByRole('img', { name: 'image.png' })).toHaveAttribute('src', 'blob:image');
    rerender(
      <ArtifactPreviewContent
        {...baseProps}
        filename="image.png"
        kind="image"
      />,
    );
    expect(screen.getByText('No image to display.')).toBeInTheDocument();
  });

  it('uses download-only fallbacks for legacy .doc and unsupported files (issue 3386)', async () => {
    const user = userEvent.setup();
    const onDownload = vi.fn();
    const { rerender } = renderWithProviders(
      <ArtifactPreviewContent
        {...baseProps}
        filename="report.doc"
        kind="doc"
        onDownload={onDownload}
      />,
    );
    expect(screen.getByText(/Word 97-2003 documents \(\.doc\) cannot be previewed/)).toBeInTheDocument();
    expect(screen.queryByText(/not available in this release/)).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Download file' }));
    expect(onDownload).toHaveBeenCalled();
    rerender(
      <ArtifactPreviewContent
        {...baseProps}
        filename="archive.zip"
        kind="unsupported"
      />,
    );
    expect(screen.getByText('This file type cannot be previewed.')).toBeInTheDocument();
  });

  it('renders the editor for code mode and an empty-data message', () => {
    const { rerender } = renderWithProviders(
      <ArtifactPreviewContent
        {...baseProps}
        filename="file.txt"
        kind="text"
        mode="code"
      />,
    );
    expect(screen.getByLabelText('Edit file.txt')).toBeInTheDocument();
    rerender(
      <ArtifactPreviewContent
        {...baseProps}
        filename="empty.tsv"
        kind="tsv"
        content=""
      />,
    );
    expect(screen.getByText('No data to display.')).toBeInTheDocument();
  });

  it('renders an HTML page in the null-origin sandboxed frame, never same-origin (issue 3377)', () => {
    renderWithProviders(
      <ArtifactPreviewContent
        {...baseProps}
        filename="page.html"
        kind="html"
        content="<h1>Page</h1><script>document.body.dataset.ran = '1'</script>"
      />,
    );
    const frame = screen.getByTestId('html-preview-iframe');
    expect(frame.tagName).toBe('IFRAME');
    expect(frame.getAttribute('sandbox')).toBe('allow-scripts');
    expect(frame.getAttribute('sandbox')).not.toContain('allow-same-origin');
    expect(frame).toHaveAttribute('title', 'page.html');
    // The page's script never runs in the app document.
    expect(document.body.dataset['ran']).toBeUndefined();
    expect(screen.queryByLabelText('Edit page.html')).not.toBeInTheDocument();
  });

  it('keeps the code editor for an HTML file in Code mode', () => {
    renderWithProviders(
      <ArtifactPreviewContent
        {...baseProps}
        filename="page.html"
        kind="html"
        mode="code"
        content="<h1>Page</h1>"
      />,
    );
    expect(screen.getByLabelText('Edit page.html')).toBeInTheDocument();
    expect(screen.queryByTestId('html-preview-iframe')).not.toBeInTheDocument();
  });

  it('renders MDX as Markdown with callouts, without its import line (issue 3379)', () => {
    renderWithProviders(
      <ArtifactPreviewContent
        {...baseProps}
        filename="a.mdx"
        kind="mdx"
        content={"import { Note } from './components'\n\n# Title\n\nplain mdx **bold**\n\n<Note>jsx note</Note>"}
      />,
    );
    expect(screen.getByRole('heading', { name: 'Title' })).toBeInTheDocument();
    expect(screen.getByText('bold').tagName).toBe('STRONG');
    const callout = screen.getByRole('note');
    expect(within(callout).getByText('Note')).toBeInTheDocument();
    expect(within(callout).getByText('jsx note')).toBeInTheDocument();
    expect(screen.queryByText(/import/)).not.toBeInTheDocument();
  });

  it('shows an MDX expression with side effects as text and runs nothing (issue 3379)', () => {
    const alertSpy = vi.spyOn(window, 'alert').mockImplementation(() => undefined);
    const title = document.title;
    renderWithProviders(
      <ArtifactPreviewContent
        {...baseProps}
        filename="evil.mdx"
        kind="mdx"
        content={"export const x = alert('export')\n\n{(() => { document.title = 'pwned'; alert(1) })()}\n\n<Chart onLoad={() => alert(2)} />"}
      />,
    );
    const preview = screen.getByTestId('artifacts-mdx-preview');
    expect(preview).toHaveTextContent("{(() => { document.title = 'pwned'; alert(1) })()}");
    expect(preview).toHaveTextContent('<Chart onLoad={() => alert(2)} />');
    expect(preview.querySelector('chart')).toBeNull();
    expect(alertSpy).not.toHaveBeenCalled();
    expect(document.title).toBe(title);
  });

  it('shows a Word document read-only in the sandboxed frame (issue 3386)', async () => {
    const docxData = await docxFixture(paragraph('QA5 docx marker'));
    renderWithProviders(
      <ArtifactPreviewContent
        {...baseProps}
        filename="a.docx"
        kind="docx"
        docxData={docxData}
      />,
    );
    const frame = await screen.findByTestId('html-preview-iframe');
    expect(frame.getAttribute('sandbox')).toBe('allow-scripts');
    expect(screen.queryByText('Preview unavailable')).not.toBeInTheDocument();
    expect(screen.queryByLabelText('Edit a.docx')).not.toBeInTheDocument();
  });

  it('hands the frame the text of the Word document', async () => {
    const frameHtml = vi.spyOn(isolatedHtmlPreview, 'IsolatedHtmlPreview').mockImplementation((({ html }: { readonly html: string }) => (
      <div data-testid="frame-html">{html}</div>
    )) as never);
    renderWithProviders(
      <ArtifactPreviewContent
        {...baseProps}
        filename="a.docx"
        kind="docx"
        docxData={await docxFixture(paragraph('QA5 docx marker'))}
      />,
    );
    await waitFor(() => expect(screen.getByTestId('frame-html')).toHaveTextContent('QA5 docx marker'));
    expect(frameHtml.mock.calls.at(-1)?.[0]).toMatchObject({ maxBytes: isolatedHtmlPreview.MAX_HTML_PREVIEW_CEILING_BYTES });
  });

  it('offers a download when a Word document cannot be rendered', async () => {
    renderWithProviders(
      <ArtifactPreviewContent
        {...baseProps}
        filename="broken.docx"
        kind="docx"
        docxData={new Blob(['not a zip'])}
      />,
    );
    expect(await screen.findByText(/This document cannot be shown/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Download file' })).toBeInTheDocument();
  });

  it('names a Word document that is too large to preview, with a download', async () => {
    vi.spyOn(docxPreview, 'renderDocxToHtml').mockRejectedValue(new docxPreview.DocxTooLargeError());
    renderWithProviders(
      <ArtifactPreviewContent
        {...baseProps}
        filename="huge.docx"
        kind="docx"
        docxData={new Blob(['PK'])}
      />,
    );
    expect(await screen.findByText(/This Word document is too large to preview/)).toBeInTheDocument();
    expect(screen.queryByText(/HTML preview is limited/)).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Download file' })).toBeInTheDocument();
  });
});
