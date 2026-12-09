import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { fetchArtifactBlob, uploadArtifactObject } from '@/shared/api/artifacts';
import * as sharedArtifacts from '@/shared/api/artifacts';
import { getConfig } from '@/shared/config';
import * as runtimeConfig from '@/shared/config';
import * as clipboard from '@/shared/lib/clipboard';
import { triggerBlobDownload } from '@/shared/lib/download';
import * as download from '@/shared/lib/download';

import { renderWithProviders } from '../__tests__/testUtils';
import type { ArtifactListItem } from '../model/types';
import * as previewContent from './ArtifactPreviewContent';
import { FilePreviewCanvas } from './FilePreviewCanvas';

function MockArtifactPreviewContent({
  kind,
  content,
  mode,
  imageUrl,
  pdfData,
  docxData,
  onChange,
  onDownload,
}: {
  readonly kind: string;
  readonly content: string;
  readonly mode: string;
  readonly imageUrl?: string;
  readonly pdfData?: Blob;
  readonly docxData?: Blob;
  readonly onChange: (value: string) => void;
  readonly onDownload: () => void;
}) {
  return (
    <div>
      <span>{kind}:{mode}</span>
      {imageUrl !== undefined && <span>image:{imageUrl}</span>}
      {pdfData !== undefined && <span>pdf:{pdfData.type}</span>}
      {docxData !== undefined && <span>docx:{docxData.type}</span>}
      <textarea
        aria-label="preview editor"
        value={content}
        onChange={(event) => onChange(event.target.value)}
      />
      <button
        type="button"
        onClick={onDownload}
      >
        Child download
      </button>
    </div>
  );
}

const file: ArtifactListItem = {
  id: 'notes.txt',
  key: 'folder/notes.txt',
  name: 'notes.txt',
  kind: 'file',
  size: 5,
};
const textBlob = { text: vi.fn().mockResolvedValue('hello') } as unknown as Blob;
const okBlob = { ok: true, data: textBlob, status: 200, headers: new Headers() } as const;

beforeEach(() => {
  vi.restoreAllMocks();
  vi.spyOn(sharedArtifacts, 'fetchArtifactBlob');
  vi.spyOn(sharedArtifacts, 'uploadArtifactObject');
  vi.spyOn(runtimeConfig, 'getConfig');
  vi.spyOn(download, 'triggerBlobDownload').mockImplementation(() => undefined);
  vi.spyOn(previewContent, 'ArtifactPreviewContent').mockImplementation(MockArtifactPreviewContent as never);
  vi.mocked(getConfig).mockReturnValue({
    status: 'ok',
    config: {
      vite_server_url: '/api/v2',
      vite_base_uri: '/',
      vite_public_project_id: 'public',
      allow_project_own_llms: false,
    },
  });
  vi.mocked(fetchArtifactBlob).mockResolvedValue(okBlob);
  vi.mocked(uploadArtifactObject).mockResolvedValue({
    ok: true,
    data: undefined,
    status: 200,
    headers: new Headers(),
  });
});

function renderPreview(overrides: Partial<Parameters<typeof FilePreviewCanvas>[0]> = {}) {
  const props = {
    file,
    projectId: 'p1',
    bucket: 'docs',
    onClose: vi.fn(),
    onDelete: vi.fn().mockResolvedValue(undefined),
    onSaved: vi.fn().mockResolvedValue(undefined),
    onUnsavedChangesUpdate: vi.fn(),
    ...overrides,
  };
  renderWithProviders(<FilePreviewCanvas {...props} />);
  return props;
}

describe('FilePreviewCanvas', () => {
  it('loads, edits, saves, downloads, and closes text files', async () => {
    const user = userEvent.setup();
    const props = renderPreview();
    const editor = await screen.findByRole('textbox', { name: 'preview editor' });
    expect(editor).toHaveValue('hello');
    await user.clear(editor);
    await user.type(editor, 'updated');
    expect(props.onUnsavedChangesUpdate).toHaveBeenLastCalledWith(true);
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(uploadArtifactObject).toHaveBeenCalledWith(expect.objectContaining({
      fileKey: 'folder/notes.txt',
      projectId: 'p1',
    })));
    expect(props.onSaved).toHaveBeenCalled();
    await user.click(screen.getByRole('button', { name: 'Download file' }));
    await waitFor(() => expect(triggerBlobDownload).toHaveBeenCalledWith(textBlob, 'notes.txt'));
    await user.click(screen.getByRole('button', { name: 'Close preview' }));
    expect(props.onClose).toHaveBeenCalled();
  });

  it('protects unsaved edits and deletes after confirmation', async () => {
    const user = userEvent.setup();
    const props = renderPreview();
    const editor = await screen.findByRole('textbox', { name: 'preview editor' });
    await user.type(editor, ' changed');
    await user.click(screen.getByRole('button', { name: 'Close preview' }));
    expect(screen.getByRole('dialog', { name: 'Discard unsaved changes?' })).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Keep editing' }));
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: 'Discard unsaved changes?' })).not.toBeInTheDocument();
    });
    await user.click(screen.getByRole('button', { name: 'Delete file' }));
    await user.click(screen.getByRole('button', { name: 'Delete' }));
    await waitFor(() => expect(props.onDelete).toHaveBeenCalledWith('folder/notes.txt'));
    expect(props.onClose).toHaveBeenCalled();
  });

  it('supports render-mode switching, discard, and download from the fallback content', async () => {
    const user = userEvent.setup();
    const props = renderPreview({
      file: { ...file, id: 'readme.md', key: 'readme.md', name: 'readme.md' },
    });
    await screen.findByText('markdown:rendered');
    await user.click(screen.getByRole('button', { name: 'Code' }));
    expect(screen.getByText('markdown:code')).toBeInTheDocument();
    const editor = screen.getByRole('textbox', { name: 'preview editor' });
    await user.type(editor, ' changed');
    await user.click(screen.getByRole('button', { name: 'Discard' }));
    expect(editor).toHaveValue('hello');
    await user.click(screen.getByRole('button', { name: 'Child download' }));
    await waitFor(() => expect(triggerBlobDownload).toHaveBeenCalled());
    expect(props.onClose).not.toHaveBeenCalled();
  });

  it('renders download-only files without fetching content', () => {
    renderPreview({
      file: { ...file, id: 'report.doc', key: 'report.doc', name: 'report.doc' },
    });
    expect(screen.getByText('doc:code')).toBeInTheDocument();
    expect(fetchArtifactBlob).not.toHaveBeenCalled();
    expect(screen.queryByRole('button', { name: 'Copy content' })).not.toBeInTheDocument();
  });

  it('fetches a Word document and shows it read-only (issue 3386)', async () => {
    const docx = new Blob(['PK'], { type: 'application/vnd.openxmlformats-officedocument.wordprocessingml.document' });
    vi.mocked(fetchArtifactBlob).mockResolvedValue({ ok: true, data: docx, status: 200, headers: new Headers() });
    renderPreview({ file: { ...file, id: 'a.docx', key: 'a.docx', name: 'a.docx', size: 3 * 1024 * 1024 } });
    expect(await screen.findByText(`docx:${docx.type}`)).toBeInTheDocument();
    expect(screen.getByText('docx:rendered')).toBeInTheDocument();
    expect(fetchArtifactBlob).toHaveBeenCalledWith(expect.objectContaining({ filePath: 'a.docx' }));
    expect(screen.queryByRole('button', { name: 'Save' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Code' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Copy content' })).not.toBeInTheDocument();
  });

  it.each([
    ['page.html', 'html'],
    ['guide.mdx', 'mdx'],
    ['README', 'markdown'],
  ])('opens %s with Code and Rendered modes, Rendered first', async (name, kind) => {
    renderPreview({ file: { ...file, id: name, key: name, name } });
    expect(await screen.findByText(`${kind}:rendered`)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Code' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Rendered' })).toBeInTheDocument();
  });

  it('shows why a save was refused by a proxy and keeps the edit (issue 3378)', async () => {
    vi.mocked(uploadArtifactObject).mockResolvedValueOnce({
      ok: false,
      error: { kind: 'http', status: 403, url: '/upload', body: '<html><body>Attention Required</body></html>' },
    });
    const user = userEvent.setup();
    const props = renderPreview({ file: { ...file, id: 'page.html', key: 'page.html', name: 'page.html' } });
    await screen.findByText('html:rendered');
    await user.click(screen.getByRole('button', { name: 'Code' }));
    const editor = screen.getByRole('textbox', { name: 'preview editor' });
    await user.type(editor, '<script>');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Failed to save file. The upload was blocked before it reached Elitea (HTTP 403 from a proxy). Ask your administrator.',
    );
    expect(editor).toHaveValue('hello<script>');
    expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled();
    expect(props.onSaved).not.toHaveBeenCalled();
  });

  it('shows the server message when a save is refused with an error envelope (issue 3378)', async () => {
    vi.mocked(uploadArtifactObject).mockResolvedValueOnce({
      ok: false,
      error: { kind: 'http', status: 413, url: '/upload', body: { error: { message: 'File exceeds the bucket size limit.' } } },
    });
    const user = userEvent.setup();
    renderPreview();
    const editor = await screen.findByRole('textbox', { name: 'preview editor' });
    await user.type(editor, ' more');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to save file. File exceeds the bucket size limit.');
  });

  it('copies the current content and confirms it (issue 3383)', async () => {
    const copy = vi.spyOn(clipboard, 'tryCopyToClipboard').mockResolvedValue(true);
    const user = userEvent.setup();
    renderPreview();
    const editor = await screen.findByRole('textbox', { name: 'preview editor' });
    await user.type(editor, ' edited');
    await user.click(screen.getByRole('button', { name: 'Copy content' }));
    expect(copy).toHaveBeenCalledWith('hello edited');
    expect(await screen.findByText('The file content has been copied to the clipboard.')).toBeInTheDocument();
  });

  it('says so when the browser refuses the copy, instead of claiming it worked (issue 3383)', async () => {
    vi.spyOn(clipboard, 'tryCopyToClipboard').mockResolvedValue(false);
    const user = userEvent.setup();
    renderPreview();
    await screen.findByRole('textbox', { name: 'preview editor' });
    await user.click(screen.getByRole('button', { name: 'Copy content' }));
    expect(await screen.findByText(/could not be copied/)).toBeInTheDocument();
    expect(screen.queryByText('The file content has been copied to the clipboard.')).not.toBeInTheDocument();
  });

  it('opens the same key in another bucket in its default mode', async () => {
    const user = userEvent.setup();
    const props = {
      file: { ...file, id: 'index.html', key: 'index.html', name: 'index.html' },
      projectId: 'p1',
      onClose: vi.fn(),
      onDelete: vi.fn().mockResolvedValue(undefined),
      onSaved: vi.fn().mockResolvedValue(undefined),
    };
    const { rerender } = renderWithProviders(<FilePreviewCanvas {...props} bucket="a" />);
    await screen.findByText('html:rendered');
    await user.click(screen.getByRole('button', { name: 'Code' }));
    expect(screen.getByText('html:code')).toBeInTheDocument();
    rerender(<FilePreviewCanvas {...props} bucket="b" />);
    expect(await screen.findByText('html:rendered')).toBeInTheDocument();
  });

  it('offers no copy action for images and PDFs (issue 3383)', async () => {
    const pdf = new Blob(['%PDF-1.7'], { type: 'application/pdf' });
    vi.mocked(fetchArtifactBlob).mockResolvedValue({ ok: true, data: pdf, status: 200, headers: new Headers() });
    renderPreview({ file: { ...file, id: 'r.pdf', key: 'r.pdf', name: 'r.pdf' } });
    await screen.findByText('pdf:application/pdf');
    expect(screen.queryByRole('button', { name: 'Copy content' })).not.toBeInTheDocument();
  });

  it('surfaces load, save, download, and runtime configuration errors', async () => {
    vi.mocked(fetchArtifactBlob).mockResolvedValueOnce({
      ok: false,
      error: { kind: 'http', status: 500, url: '/file', body: null },
    });
    const user = userEvent.setup();
    renderPreview();
    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to load');

    vi.mocked(fetchArtifactBlob).mockResolvedValueOnce({
      ok: false,
      error: { kind: 'http', status: 500, url: '/file', body: null },
    });
    await user.click(screen.getByRole('button', { name: 'Download file' }));
    expect(screen.getByRole('alert')).toHaveTextContent('Failed to download');

    vi.mocked(getConfig).mockReturnValueOnce({ status: 'missing', missing: ['vite_server_url'], reasons: {} });
    await user.click(screen.getByRole('button', { name: 'Download file' }));
    expect(screen.getByRole('alert')).toHaveTextContent('Runtime configuration');
  });

  it('previews a PDF read-only from its fetched bytes', async () => {
    const pdf = new Blob(['%PDF-1.7'], { type: 'application/pdf' });
    vi.mocked(fetchArtifactBlob).mockResolvedValue({ ok: true, data: pdf, status: 200, headers: new Headers() });
    renderPreview({ file: { ...file, id: 'report.pdf', key: 'docs/report.pdf', name: 'report.pdf' } });
    expect(await screen.findByText('pdf:application/pdf')).toBeInTheDocument();
    expect(fetchArtifactBlob).toHaveBeenCalledWith(expect.objectContaining({ filePath: 'docs/report.pdf' }));
    expect(screen.queryByRole('button', { name: 'Save' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Code' })).not.toBeInTheDocument();
  });

  it('does not fetch a PDF over the size limit', () => {
    renderPreview({ file: { ...file, id: 'big.pdf', key: 'big.pdf', name: 'big.pdf', size: 3 * 1024 * 1024 } });
    expect(screen.getByText('pdf:rendered')).toBeInTheDocument();
    expect(fetchArtifactBlob).not.toHaveBeenCalled();
  });

  it('shows an untyped SVG as an image/svg+xml object URL, and revokes it on unmount', async () => {
    const svg = new Blob(['<svg xmlns="http://www.w3.org/2000/svg"/>'], { type: 'application/octet-stream' });
    vi.mocked(fetchArtifactBlob).mockResolvedValue({ ok: true, data: svg, status: 200, headers: new Headers() });
    const createObjectURL = vi.fn((_blob: Blob) => 'blob:svg-preview');
    const revokeObjectURL = vi.fn();
    vi.stubGlobal('URL', Object.assign(URL, { createObjectURL, revokeObjectURL }));
    const { unmount } = renderWithProviders(
      <FilePreviewCanvas
        file={{ ...file, id: 'logo.svg', key: 'logo.svg', name: 'logo.svg' }}
        projectId="p1"
        bucket="docs"
        onClose={vi.fn()}
        onDelete={vi.fn()}
        onSaved={vi.fn()}
      />,
    );
    expect(await screen.findByText('image:blob:svg-preview')).toBeInTheDocument();
    expect(createObjectURL.mock.calls[0]?.[0].type).toBe('image/svg+xml');
    expect(screen.queryByRole('button', { name: 'Save' })).not.toBeInTheDocument();
    unmount();
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:svg-preview');
    vi.unstubAllGlobals();
  });

  it('keeps the preview open when deletion fails', async () => {
    const user = userEvent.setup();
    const props = renderPreview({
      onDelete: vi.fn().mockRejectedValue(new Error('delete failure')),
    });
    await screen.findByRole('textbox', { name: 'preview editor' });
    await user.click(screen.getByRole('button', { name: 'Delete file' }));
    await user.click(screen.getByRole('button', { name: 'Delete' }));
    expect(await screen.findByText('Failed to delete file.')).toBeInTheDocument();
    expect(props.onClose).not.toHaveBeenCalled();
  });
});
