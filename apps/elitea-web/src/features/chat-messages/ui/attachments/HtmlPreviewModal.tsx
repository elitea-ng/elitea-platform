import type { ReactNode } from 'react';
import { useEffect, useState } from 'react';

import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { fetchArtifactBlob } from '@/shared/api/artifacts';
import { getConfig } from '@/shared/config';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';
import { IsolatedHtmlPreview, MAX_HTML_PREVIEW_BYTES } from '@/shared/ui/IsolatedHtmlPreview';

import { isSupportedHtmlBlob, readDataUrlHtml } from './htmlPreview.helpers';

export type HtmlPreviewSource =
  | { readonly kind: 'inline'; readonly html: string }
  | { readonly kind: 'file'; readonly file: File }
  | { readonly kind: 'data-url'; readonly url: string }
  | { readonly kind: 'artifact'; readonly projectId: string; readonly bucket: string; readonly filePath: string };

export interface HtmlPreviewModalProps {
  readonly open: boolean;
  readonly onClose: () => void;
  readonly fileName: string;
  readonly source: HtmlPreviewSource | undefined;
  readonly onDownload?: (() => void) | undefined;
}

type LoadState =
  | { readonly status: 'idle' }
  | { readonly status: 'loading' }
  | { readonly status: 'ready'; readonly html: string }
  | { readonly status: 'too_large' }
  | { readonly status: 'error'; readonly message: string };

async function loadFromSource(source: HtmlPreviewSource, signal: AbortSignal): Promise<LoadState> {
  if (source.kind === 'inline') {
    return { status: 'ready', html: source.html };
  }
  if (source.kind === 'file') {
    if (source.file.size > MAX_HTML_PREVIEW_BYTES) return { status: 'too_large' };
    if (!isSupportedHtmlBlob(source.file)) {
      return { status: 'error', message: t('features.chatMessages.htmlPreview.unsupportedType', 'Unsupported binary payload for HTML preview.') };
    }
    const html = await source.file.text();
    if (html.includes('\0')) {
      return { status: 'error', message: t('features.chatMessages.htmlPreview.unsupportedType', 'Unsupported binary payload for HTML preview.') };
    }
    return signal.aborted ? { status: 'idle' } : { status: 'ready', html };
  }
  if (source.kind === 'data-url') {
    const decoded = readDataUrlHtml(source.url);
    if (!decoded.ok) {
      return decoded.reason === 'size_exceeded'
        ? { status: 'too_large' }
        : { status: 'error', message: t('features.chatMessages.htmlPreview.invalidDataUrl', 'HTML attachment could not be decoded.') };
    }
    return { status: 'ready', html: decoded.html };
  }
  const config = getConfig();
  if (config.status !== 'ok') {
    return { status: 'error', message: t('features.chatMessages.htmlPreview.unavailable', 'HTML preview is unavailable right now.') };
  }
  const result = await fetchArtifactBlob({
    baseUrl: config.config.vite_server_url,
    projectId: source.projectId,
    bucket: source.bucket,
    filePath: source.filePath,
    signal,
    maximumBytes: MAX_HTML_PREVIEW_BYTES,
  });
  if (signal.aborted) return { status: 'idle' };
  if (!result.ok) {
    if (result.error.kind === 'network' && result.error.message.includes('byte limit')) {
      return { status: 'too_large' };
    }
    return { status: 'error', message: t('features.chatMessages.htmlPreview.loadFailed', 'Failed to load HTML preview.') };
  }
  if (!isSupportedHtmlBlob(result.data)) {
    return { status: 'error', message: t('features.chatMessages.htmlPreview.unsupportedType', 'Unsupported binary payload for HTML preview.') };
  }
  const html = await result.data.text();
  if (html.includes('\0')) {
    return { status: 'error', message: t('features.chatMessages.htmlPreview.unsupportedType', 'Unsupported binary payload for HTML preview.') };
  }
  return signal.aborted ? { status: 'idle' } : { status: 'ready', html };
}

/**
 * Modal hosting `IsolatedHtmlPreview` behind `BaseModal`, loading artifact bytes
 * with the strict 2 MiB cap and offering download-only fallback on overflow/error.
 */
export function HtmlPreviewModal({ open, onClose, fileName, source, onDownload }: HtmlPreviewModalProps): ReactNode {
  const [state, setState] = useState<LoadState>({ status: 'idle' });
  const [viewMode, setViewMode] = useState<'preview' | 'code'>('preview');
  const sourceKind = source?.kind;
  const inlineHtml = source?.kind === 'inline' ? source.html : undefined;
  const sourceFile = source?.kind === 'file' ? source.file : undefined;
  const dataUrl = source?.kind === 'data-url' ? source.url : undefined;
  const projectId = source?.kind === 'artifact' ? source.projectId : undefined;
  const bucket = source?.kind === 'artifact' ? source.bucket : undefined;
  const filePath = source?.kind === 'artifact' ? source.filePath : undefined;

  useEffect(() => {
    const stableSource: HtmlPreviewSource | undefined =
      sourceKind === 'inline' && inlineHtml !== undefined
        ? { kind: 'inline', html: inlineHtml }
        : sourceKind === 'file' && sourceFile !== undefined
          ? { kind: 'file', file: sourceFile }
          : sourceKind === 'data-url' && dataUrl !== undefined
            ? { kind: 'data-url', url: dataUrl }
            : sourceKind === 'artifact' && projectId !== undefined && bucket !== undefined && filePath !== undefined
              ? { kind: 'artifact', projectId, bucket, filePath }
              : undefined;
    if (!open || !stableSource) {
      setState({ status: 'idle' });
      setViewMode('preview');
      return undefined;
    }
    setViewMode('preview');
    const controller = new AbortController();
    setState({ status: 'loading' });
    void loadFromSource(stableSource, controller.signal)
      .then((next) => {
        if (!controller.signal.aborted) setState(next);
      })
      .catch(() => {
        if (!controller.signal.aborted) {
          setState({ status: 'error', message: t('features.chatMessages.htmlPreview.loadFailed', 'Failed to load HTML preview.') });
        }
      });
    return () => controller.abort();
  }, [open, sourceKind, inlineHtml, sourceFile, dataUrl, projectId, bucket, filePath]);

  const headerActions = (
    <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
      {state.status === 'ready' && (
        <Box
          component="fieldset"
          aria-label={t('features.chatMessages.htmlPreview.viewMode', 'View mode')}
          sx={(theme: Theme) => ({
            m: 0,
            display: 'inline-flex',
            alignItems: 'center',
            gap: 0.5,
            p: 0.5,
            borderRadius: theme.vars.shape.radiusSm,
            border: `1px solid ${theme.vars.palette.role.border}`,
            backgroundColor: theme.vars.palette.role.surface,
          })}
        >
          <BaseBtn
            variant={viewMode === 'preview' ? 'contained' : 'text'}
            size="small"
            aria-pressed={viewMode === 'preview'}
            data-testid="html-preview-mode-preview"
            onClick={() => setViewMode('preview')}
          >
            {t('features.chatMessages.htmlPreview.previewTab', 'Preview')}
          </BaseBtn>
          <BaseBtn
            variant={viewMode === 'code' ? 'contained' : 'text'}
            size="small"
            aria-pressed={viewMode === 'code'}
            data-testid="html-preview-mode-code"
            onClick={() => setViewMode('code')}
          >
            {t('features.chatMessages.htmlPreview.codeTab', 'Code')}
          </BaseBtn>
        </Box>
      )}
      {onDownload && (
        <BaseBtn variant="secondary" size="small" onClick={onDownload} data-testid="html-preview-modal-download">
          {t('features.chatMessages.htmlPreview.download', 'Download HTML')}
        </BaseBtn>
      )}
    </Box>
  );

  const content = (
    <Box sx={{ display: 'flex', flexDirection: 'column', minHeight: 400, height: '100%' }}>
      {state.status === 'loading' && (
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1.5, p: 2 }}>
          <CircularProgress size={16} />
          <Typography variant="bodySmall" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
            {t('common.loading', 'Loading...')}
          </Typography>
        </Box>
      )}
      {state.status === 'too_large' && (
        <Box data-testid="html-preview-fallback" sx={{ display: 'flex', flexDirection: 'column', alignItems: 'flex-start', gap: 1.5, p: 2 }}>
          <Typography variant="bodyMedium" sx={(theme: Theme) => ({ color: theme.vars.palette.role.text })}>
            {t(
              'features.chatMessages.htmlPreview.tooLarge',
              'HTML preview is limited to {{limitMiB}} MiB. Download the file to view it locally.',
              { limitMiB: Math.round(MAX_HTML_PREVIEW_BYTES / (1024 * 1024)) },
            )}
          </Typography>
          {onDownload && (
            <BaseBtn data-testid="html-preview-download-fallback" variant="contained" size="small" onClick={onDownload}>
              {t('features.chatMessages.htmlPreview.download', 'Download HTML')}
            </BaseBtn>
          )}
        </Box>
      )}
      {state.status === 'error' && (
        <Box data-testid="html-preview-error" sx={{ display: 'flex', flexDirection: 'column', alignItems: 'flex-start', gap: 1.5, p: 2 }}>
          <Typography role="alert" variant="bodyMedium" sx={(theme: Theme) => ({ color: theme.vars.palette.role.danger })}>
            {state.message}
          </Typography>
          {onDownload && (
            <BaseBtn variant="outlined" size="small" onClick={onDownload}>
              {t('features.chatMessages.htmlPreview.download', 'Download HTML')}
            </BaseBtn>
          )}
        </Box>
      )}
      {state.status === 'ready' && viewMode === 'preview' && (
        <IsolatedHtmlPreview html={state.html} title={fileName} onDownload={onDownload} />
      )}
      {state.status === 'ready' && viewMode === 'code' && (
        <Box
          component="pre"
          data-testid="html-preview-code"
          sx={(theme: Theme) => ({
            m: 0,
            p: 2,
            flex: 1,
            minHeight: 360,
            overflow: 'auto',
            borderRadius: theme.vars.shape.radiusSm,
            border: `1px solid ${theme.vars.palette.role.border}`,
            backgroundColor: theme.vars.palette.role.codeBg,
            color: theme.vars.palette.role.text,
            fontFamily: theme.typography.fontFamilyMono,
            fontSize: theme.typography.bodySmall.fontSize,
            lineHeight: 1.5,
            whiteSpace: 'pre-wrap',
            wordBreak: 'break-word',
          })}
        >
          {state.html}
        </Box>
      )}
    </Box>
  );

  return (
    <BaseModal
      open={open}
      onClose={onClose}
      variant="complex"
      fullscreen="wide"
      data-testid="html-preview-modal"
      title={fileName}
      header={{ actions: headerActions }}
      content={content}
    />
  );
}
