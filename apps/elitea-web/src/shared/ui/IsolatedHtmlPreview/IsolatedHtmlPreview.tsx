import type { ReactNode } from 'react';
import { useCallback, useMemo, useRef } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { BaseBtn } from '../BaseBtn';

import {
  HTML_PREVIEW_SANDBOX,
  MAX_HTML_PREVIEW_BYTES,
  MAX_HTML_PREVIEW_CEILING_BYTES,
  buildSandboxedHtmlSrcDoc,
} from './sandboxedHtml';

const PREVIEW_SANDBOX_HOST_URL = '/app/preview-sandbox.html';
const PREVIEW_SANDBOX_MESSAGE_TYPE = 'elitea-html-preview';

export interface IsolatedHtmlPreviewProps {
  /** Raw HTML document string to preview inside a null-origin sandboxed iframe. */
  readonly html: string;
  /** Accessible title for the iframe. */
  readonly title: string;
  /** Optional download fallback invoked when size limit is exceeded or user downloads. */
  readonly onDownload?: (() => void) | undefined;
  /**
   * Size cap for `html`, in bytes. Defaults to 2 MiB (the chat preview's cap);
   * a caller that renders a document it built itself (the Artifacts DOCX
   * preview) may raise it, never above `MAX_HTML_PREVIEW_CEILING_BYTES`.
   */
  readonly maxBytes?: number | undefined;
}

const frameSx = (theme: Theme) => ({
  width: '100%',
  height: '100%',
  minHeight: 360,
  border: `1px solid ${theme.vars.palette.role.border}`,
  borderRadius: theme.vars.shape.radiusSm,
  backgroundColor: theme.vars.palette.role.bg,
  display: 'block',
});

const fallbackSx = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  alignItems: 'flex-start',
  gap: 1.5,
  p: 2,
  borderRadius: theme.vars.shape.radiusMd,
  border: `1px solid ${theme.vars.palette.role.border}`,
  backgroundColor: theme.vars.palette.role.surface,
});

/**
 * Isolated null-origin HTML preview.
 * Renders untrusted HTML ONLY inside `<iframe sandbox="allow-scripts">` (never
 * `allow-same-origin`) via `/app/preview-sandbox.html` + `postMessage` with a
 * strict CSP and a 2 MiB size cap. Shared by the chat attachment preview and
 * the Artifacts HTML and DOCX previews (issues 3377, 3386): one sandbox, one
 * policy, wherever untrusted markup is shown.
 */
export function IsolatedHtmlPreview({
  html,
  title,
  onDownload,
  maxBytes = MAX_HTML_PREVIEW_BYTES,
}: IsolatedHtmlPreviewProps): ReactNode {
  const iframeRef = useRef<HTMLIFrameElement>(null);
  const prepared = useMemo(() => buildSandboxedHtmlSrcDoc(html, maxBytes), [html, maxBytes]);
  const handleLoad = useCallback(() => {
    const target = iframeRef.current?.contentWindow;
    if (!target || !prepared.ok) return;
    target.postMessage({ type: PREVIEW_SANDBOX_MESSAGE_TYPE, html: prepared.srcDoc }, '*');
  }, [prepared]);

  if (!prepared.ok) {
    const message =
      prepared.reason === 'size_exceeded'
        ? t(
            'features.chatMessages.htmlPreview.tooLarge',
            'HTML preview is limited to {{limitMiB}} MiB. Download the file to view it locally.',
            { limitMiB: Math.round(Math.min(maxBytes, MAX_HTML_PREVIEW_CEILING_BYTES) / (1024 * 1024)) },
          )
        : prepared.reason === 'invalid'
          ? t('features.chatMessages.htmlPreview.unsupportedType', 'Unsupported binary payload for HTML preview.')
          : t('features.chatMessages.htmlPreview.empty', 'The HTML file is empty and cannot be previewed.');
    return (
      <Box data-testid="html-preview-fallback" sx={fallbackSx}>
        <Typography variant="bodyMedium" sx={(theme: Theme) => ({ color: theme.vars.palette.role.text })}>
          {message}
        </Typography>
        {onDownload && (
          <BaseBtn data-testid="html-preview-download-fallback" variant="contained" size="small" onClick={onDownload}>
            {t('features.chatMessages.htmlPreview.download', 'Download HTML')}
          </BaseBtn>
        )}
      </Box>
    );
  }

  return (
    <Box
      component="iframe"
      ref={iframeRef}
      key={prepared.srcDoc}
      data-testid="html-preview-iframe"
      title={title}
      sandbox={HTML_PREVIEW_SANDBOX}
      src={PREVIEW_SANDBOX_HOST_URL}
      referrerPolicy="no-referrer"
      onLoad={handleLoad}
      sx={frameSx}
    />
  );
}
