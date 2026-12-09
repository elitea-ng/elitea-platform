import type { ReactNode } from 'react';
import { useCallback, useEffect, useMemo, useState } from 'react';

import CloseIcon from '@mui/icons-material/Close';
import ContentCopyOutlinedIcon from '@mui/icons-material/ContentCopyOutlined';
import CloudDownloadOutlinedIcon from '@mui/icons-material/CloudDownloadOutlined';
import DeleteOutlinedIcon from '@mui/icons-material/DeleteOutlined';
import OpenInNewOutlinedIcon from '@mui/icons-material/OpenInNewOutlined';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import CircularProgress from '@mui/material/CircularProgress';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';
import IconButton from '@mui/material/IconButton';
import Snackbar from '@mui/material/Snackbar';
import ToggleButton from '@mui/material/ToggleButton';
import ToggleButtonGroup from '@mui/material/ToggleButtonGroup';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { fetchArtifactBlob, uploadArtifactObject } from '@/shared/api/artifacts';
import { getConfig } from '@/shared/config';
import { t } from '@/shared/i18n';
import { tryCopyToClipboard } from '@/shared/lib/clipboard';
import { triggerBlobDownload } from '@/shared/lib/download';

import {
  artifactKindHasRenderedMode,
  artifactPreviewKind,
  canPreviewArtifact,
  isArtifactPreviewableSize,
  type ArtifactPreviewKind,
} from '../lib/artifactParsers';
import { describeUploadFailure } from '../lib/uploadFailure';
import type { ArtifactListItem } from '../model/types';
import { useArtifactPreviewContent } from '../model/useArtifactPreviewContent';
import { ArtifactPreviewContent } from './ArtifactPreviewContent';

interface FilePreviewCanvasProps {
  readonly file: ArtifactListItem;
  readonly projectId: string;
  readonly bucket: string;
  readonly onClose: () => void;
  readonly onDelete: (key: string) => Promise<unknown>;
  readonly onSaved: () => unknown;
  readonly onUnsavedChangesUpdate?: (hasChanges: boolean) => void;
  /**
   * Opens this file in the richer canvas editor (issue #878) — syntax
   * highlighting, the mermaid split-view, the table grid — instead of the
   * plain text area below. Omitted, no such control renders (the CALLER
   * decides eligibility by filename, since this component's own `kind`
   * mapping is narrower than canvas's and the two must not silently drift).
   */
  readonly onOpenInCanvas?: () => void;
}

/** Images, PDFs and Word documents are shown, never edited: no Code mode, no Save, no Copy. */
function isShownOnly(kind: ArtifactPreviewKind): boolean {
  return kind === 'image' || kind === 'pdf' || kind === 'docx';
}

function initialMode(kind: ArtifactPreviewKind): 'code' | 'rendered' {
  return artifactKindHasRenderedMode(kind) || isShownOnly(kind) ? 'rendered' : 'code';
}

// oxlint-disable-next-line complexity -- this is the preview state machine across text, image, unavailable, save, and delete modes.
export function FilePreviewCanvas(props: FilePreviewCanvasProps): ReactNode {
  const kind = useMemo(() => artifactPreviewKind(props.file.name), [props.file.name]);
  const isOversized = useMemo(() => !isArtifactPreviewableSize(props.file.size, kind), [kind, props.file.size]);
  const supportsRendered = artifactKindHasRenderedMode(kind);
  const needsContent = canPreviewArtifact(props.file.name, props.file.size);
  const editable = needsContent && !isShownOnly(kind);
  const [mode, setMode] = useState<'code' | 'rendered'>(initialMode(kind));
  const {
    originalContent,
    setOriginalContent,
    editedContent,
    setEditedContent,
    imageUrl,
    fileData,
    loading,
    error,
    setError,
  } = useArtifactPreviewContent({
    projectId: props.projectId,
    bucket: props.bucket,
    fileKey: props.file.key,
    fileName: props.file.name,
    fileSize: props.file.size,
    lastModified: props.file.lastModified,
    kind,
    needsContent,
  });
  const [saving, setSaving] = useState(false);
  const [copyOutcome, setCopyOutcome] = useState<'copied' | 'failed'>();
  const [closeConfirmation, setCloseConfirmation] = useState(false);
  const [deleteConfirmation, setDeleteConfirmation] = useState(false);
  const hasChanges = editedContent !== originalContent;

  const onUnsavedChangesUpdate = props.onUnsavedChangesUpdate;
  useEffect(() => onUnsavedChangesUpdate?.(hasChanges), [hasChanges, onUnsavedChangesUpdate]);

  // Another file (key, name or bucket) starts in its kind's default mode. A save
  // of THIS file changes its size and lastModified but deliberately keeps the
  // mode the user is in, so saving from Code mode does not jump to Rendered.
  useEffect(() => {
    setMode(initialMode(kind));
  }, [kind, props.bucket, props.file.key, props.file.name]);

  const download = useCallback(async () => {
    const config = getConfig();
    if (config.status !== 'ok') {
      setError('Runtime configuration is unavailable.');
      return;
    }
    const result = await fetchArtifactBlob({
      baseUrl: config.config.vite_server_url,
      projectId: props.projectId,
      bucket: props.bucket,
      filePath: props.file.key,
    });
    if (result.ok) triggerBlobDownload(result.data, props.file.name);
    else setError('Failed to download file.');
  }, [props.bucket, props.file.key, props.file.name, props.projectId, setError]);

  const save = useCallback(async () => {
    if (!hasChanges || !editable) return;
    const config = getConfig();
    if (config.status !== 'ok') {
      setError('Runtime configuration is unavailable.');
      return;
    }
    setSaving(true);
    setError(undefined);
    const blob = new Blob([editedContent], { type: 'text/plain' });
    const result = await uploadArtifactObject({
      baseUrl: config.config.vite_server_url,
      projectId: props.projectId,
      bucket: props.bucket,
      fileKey: props.file.key,
      file: blob,
    });
    setSaving(false);
    if (!result.ok) {
      // The reason, not just the fact (issue 3378): a proxy or WAF refusal is
      // named as one, and the server's own message is shown as it is. The
      // edit stays in the editor, so Save can be tried again.
      setError(`Failed to save file. ${describeUploadFailure(result.error)}`);
      return;
    }
    setOriginalContent(editedContent);
    await props.onSaved();
  }, [editable, editedContent, hasChanges, props, setError, setOriginalContent]);

  const copyContent = useCallback(() => {
    void tryCopyToClipboard(editedContent).then((copied) => setCopyOutcome(copied ? 'copied' : 'failed'));
  }, [editedContent]);

  const requestClose = (): void => {
    if (hasChanges) setCloseConfirmation(true);
    else props.onClose();
  };

  return (
    <Box sx={rootSx}>
      <Box sx={headerSx}>
        <Box>
          <Typography variant="headingSmall">{props.file.name}</Typography>
          <Typography variant="bodySmall">{props.bucket} / {props.file.key}</Typography>
        </Box>
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
          {supportsRendered && (
            <ToggleButtonGroup
              exclusive
              size="small"
              value={mode}
              onChange={(_event, value: 'code' | 'rendered' | null) => {
                if (value !== null) setMode(value);
              }}
            >
              <ToggleButton value="code">{t('artifacts.preview.code', 'Code')}</ToggleButton>
              <ToggleButton value="rendered">{t('artifacts.preview.rendered', 'Rendered')}</ToggleButton>
            </ToggleButtonGroup>
          )}
          {editable && (
            <>
              <Button
                disabled={!hasChanges || saving}
                onClick={() => setEditedContent(originalContent)}
              >
                {t('common.discard', 'Discard')}
              </Button>
              <Button
                variant="contained"
                disabled={!hasChanges || saving}
                onClick={() => void save()}
              >
                {saving ? t('common.saving', 'Saving…') : t('common.save', 'Save')}
              </Button>
            </>
          )}
          {editable && (
            <Tooltip title={t('artifacts.preview.copyContent', 'Copy content')}>
              <IconButton
                aria-label={t('artifacts.preview.copyContentAria', 'Copy content')}
                onClick={copyContent}
                disabled={loading}
                data-testid="artifacts-copy-content"
              >
                <ContentCopyOutlinedIcon />
              </IconButton>
            </Tooltip>
          )}
          {props.onOpenInCanvas && (
            <Tooltip title={t('artifacts.preview.openInCanvas', 'Open in canvas')}>
              <IconButton
                aria-label={t('artifacts.preview.openInCanvasAria', 'Open in canvas')}
                onClick={props.onOpenInCanvas}
                data-testid="artifacts-open-in-canvas"
              >
                <OpenInNewOutlinedIcon />
              </IconButton>
            </Tooltip>
          )}
          <Tooltip title={t('common.download', 'Download')}>
            <IconButton
              aria-label={t('artifacts.preview.downloadAria', 'Download file')}
              onClick={() => void download()}
            >
              <CloudDownloadOutlinedIcon />
            </IconButton>
          </Tooltip>
          <Tooltip title={t('common.delete', 'Delete')}>
            <IconButton
              aria-label={t('artifacts.preview.deleteAria', 'Delete file')}
              onClick={() => setDeleteConfirmation(true)}
            >
              <DeleteOutlinedIcon />
            </IconButton>
          </Tooltip>
          <IconButton
            aria-label={t('artifacts.preview.closeAria', 'Close preview')}
            onClick={requestClose}
          >
            <CloseIcon />
          </IconButton>
        </Box>
      </Box>
      {error !== undefined && <Typography role="alert" sx={{ p: 2 }}>{error}</Typography>}
      <Box sx={contentSx}>
        {loading ? (
          <CircularProgress aria-label={t('artifacts.preview.loadingAria', 'Loading file content')} />
        ) : (
          <ArtifactPreviewContent
            kind={kind}
            filename={props.file.name}
            content={editedContent}
            {...(imageUrl === undefined ? {} : { imageUrl })}
            {...(fileData !== undefined && kind === 'pdf' ? { pdfData: fileData } : {})}
            {...(fileData !== undefined && kind === 'docx' ? { docxData: fileData } : {})}
            mode={mode}
            isOversized={isOversized}
            onChange={setEditedContent}
            onDownload={() => void download()}
          />
        )}
      </Box>
      <Snackbar
        open={copyOutcome !== undefined}
        autoHideDuration={3000}
        onClose={() => setCopyOutcome(undefined)}
        anchorOrigin={{ vertical: 'bottom', horizontal: 'center' }}
      >
        <Alert
          onClose={() => setCopyOutcome(undefined)}
          severity={copyOutcome === 'failed' ? 'error' : 'success'}
          variant="filled"
        >
          {copyOutcome === 'failed'
            ? t('artifacts.preview.contentCopyFailed', 'The content could not be copied. The browser blocked access to the clipboard.')
            : t('artifacts.preview.contentCopied', 'The file content has been copied to the clipboard.')}
        </Alert>
      </Snackbar>
      <Dialog
        open={closeConfirmation}
        onClose={() => setCloseConfirmation(false)}
      >
        <DialogTitle>{t('artifacts.preview.discardTitle', 'Discard unsaved changes?')}</DialogTitle>
        <DialogContent>
          {t('artifacts.preview.discardDescription', 'Your edits to {{name}} will be lost.', {
            name: props.file.name,
          })}
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setCloseConfirmation(false)}>
            {t('artifacts.preview.keepEditing', 'Keep editing')}
          </Button>
          <Button
            color="warning"
            onClick={props.onClose}
          >
            {t('common.discard', 'Discard')}
          </Button>
        </DialogActions>
      </Dialog>
      <Dialog
        open={deleteConfirmation}
        onClose={() => setDeleteConfirmation(false)}
      >
        <DialogTitle>{t('artifacts.preview.deleteTitle', 'Delete file?')}</DialogTitle>
        <DialogContent>
          {t('artifacts.preview.deleteDescription', 'This will permanently remove {{name}}.', {
            name: props.file.name,
          })}
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setDeleteConfirmation(false)}>{t('common.cancel', 'Cancel')}</Button>
          <Button
            color="error"
            variant="contained"
            onClick={() => {
              void props.onDelete(props.file.key)
                .then(props.onClose)
                .catch(() => setError('Failed to delete file.'));
            }}
          >
            {t('common.delete', 'Delete')}
          </Button>
        </DialogActions>
      </Dialog>
    </Box>
  );
}

const rootSx: SxProps<Theme> = { height: '100%', display: 'flex', flexDirection: 'column', overflow: 'hidden' };
const headerSx: SxProps<Theme> = (theme) => ({
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  gap: theme.spacing(2),
  padding: theme.spacing(2),
  borderBottom: `0.0625rem solid ${theme.vars.palette.border.artifactDivider}`,
});
const contentSx: SxProps<Theme> = (theme) => ({
  flex: 1,
  overflow: 'auto',
  display: 'grid',
  placeItems: 'stretch',
  padding: theme.spacing(2),
  backgroundColor: theme.vars.palette.background.secondary,
});
