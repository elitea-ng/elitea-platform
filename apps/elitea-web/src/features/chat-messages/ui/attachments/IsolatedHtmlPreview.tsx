import type { ReactNode } from 'react';
import { useMemo } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import {
  HTML_PREVIEW_SANDBOX,
  MAX_HTML_PREVIEW_BYTES,
  buildSandboxedHtmlSrcDoc,
} from './htmlPreview.helpers';

export interface IsolatedHtmlPreviewProps {
  /** Raw HTML document string to preview inside a null-origin sandboxed iframe. */
  readonly html: string;
  /** Accessible title for the iframe. */
  readonly title: string;
  /** Optional download fallback invoked when size limit is exceeded or user downloads. */
  readonly onDownload?: (() => void) | undefined;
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
 * `allow-same-origin`) with a strict meta CSP and a 2 MiB size cap.
 */
export function IsolatedHtmlPreview({ html, title, onDownload }: IsolatedHtmlPreviewProps): ReactNode {
  const prepared = useMemo(() => buildSandboxedHtmlSrcDoc(html), [html]);

  if (!prepared.ok) {
    const message =
      prepared.reason === 'size_exceeded'
        ? t(
            'features.chatMessages.htmlPreview.tooLarge',
            'HTML preview is limited to {{limitMiB}} MiB. Download the file to view it locally.',
            { limitMiB: Math.round(MAX_HTML_PREVIEW_BYTES / (1024 * 1024)) },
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
      data-testid="html-preview-iframe"
      title={title}
      sandbox={HTML_PREVIEW_SANDBOX}
      srcDoc={prepared.srcDoc}
      referrerPolicy="no-referrer"
      sx={frameSx}
    />
  );
}
