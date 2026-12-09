import type { ReactNode } from 'react';
import { useEffect, useState } from 'react';

import CircularProgress from '@mui/material/CircularProgress';

import { t } from '@/shared/i18n';
import { IsolatedHtmlPreview, MAX_HTML_PREVIEW_CEILING_BYTES } from '@/shared/ui/IsolatedHtmlPreview';

import { DocxTooLargeError, renderDocxToHtml } from '../lib/docxPreview';
import { PreviewUnavailable } from './PreviewUnavailable';

interface DocxPreviewProps {
  /** The fetched bytes of the `.docx` file. */
  readonly data: Blob;
  readonly filename: string;
  readonly onDownload: () => void;
}

type DocxRender =
  | { readonly status: 'loading' }
  | { readonly status: 'ready'; readonly html: string }
  | { readonly status: 'failed' }
  | { readonly status: 'tooLarge' };

/**
 * A view-only Word document (issue 3386, owner decision 2026-12-09): the file
 * is rendered to a static page (`renderDocxToHtml`) and shown in the same
 * null-origin sandboxed frame as an HTML file. No editing, no save-back.
 * Embedded images make the page larger than the file, so the frame takes the
 * highest cap the sandbox allows rather than the 2 MiB HTML default.
 */
export function DocxPreview({ data, filename, onDownload }: DocxPreviewProps): ReactNode {
  const [render, setRender] = useState<DocxRender>({ status: 'loading' });

  useEffect(() => {
    let active = true;
    setRender({ status: 'loading' });
    renderDocxToHtml(data)
      .then((html) => {
        if (active) setRender({ status: 'ready', html });
      })
      .catch((error: unknown) => {
        if (active) setRender({ status: error instanceof DocxTooLargeError ? 'tooLarge' : 'failed' });
      });
    return () => {
      active = false;
    };
  }, [data]);

  if (render.status === 'loading') {
    return <CircularProgress aria-label={t('artifacts.preview.docxLoadingAria', 'Loading document')} />;
  }
  if (render.status === 'tooLarge') {
    return (
      <PreviewUnavailable
        message={t(
          'artifacts.preview.docxTooLarge',
          'This Word document is too large to preview. Download it to open it in Word.',
        )}
        onDownload={onDownload}
      />
    );
  }
  if (render.status === 'failed') {
    return (
      <PreviewUnavailable
        message={t(
          'artifacts.preview.docxFailed',
          'This document cannot be shown. It may be damaged or not a Word document. Download it to open it.',
        )}
        onDownload={onDownload}
      />
    );
  }
  return (
    <IsolatedHtmlPreview
      html={render.html}
      title={filename}
      onDownload={onDownload}
      maxBytes={MAX_HTML_PREVIEW_CEILING_BYTES}
    />
  );
}
