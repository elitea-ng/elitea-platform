/**
 * Ported from `apps/elitea-ui/src/components/Chat/ToolModal.jsx` — renders
 * a modal for viewing tool execution details.
 *
 * The first pass rendered three stacked `<pre>` blocks in a `maxWidth="md"`
 * dialog. This pass restores the baseline's real layout: a wide dialog
 * whose body is a 50/50 horizontal split, `INPUT` on the left and `OUTPUT`
 * on the right, each a read-only CodeMirror editor with a line-number
 * gutter, a language selector and a copy button (see `ToolModalPane`).
 *
 * Deviations from the baseline:
 *  - The split is a CSS grid, not `react-split`: the draggable gutter would
 *    need a new runtime dependency (a toolchain-level decision, spec §2.5)
 *    for a resize affordance, while the 50/50 layout itself is the part the
 *    user actually sees. Resizing is a disclosed, deliberate gap.
 *  - `toolAction.content` has no pane of its own (the baseline modal takes
 *    `input`/`output` only). It is used as the OUTPUT text when the action
 *    carries no `toolOutputs`, which is how `ActionView` already treats the
 *    two fields for its own preview line.
 */
import { useCallback, useContext, useMemo, useState, type ReactNode } from 'react';

import AttachFileIcon from '@mui/icons-material/AttachFile';
import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import Dialog from '@mui/material/Dialog';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';
import IconButton from '@mui/material/IconButton';
import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';

import CloseIcon from '@mui/icons-material/Close';

import { downloadAttachmentFromArtifact } from '@/entities/attachment';
import { getConfig } from '@/shared/config';
import { t } from '@/shared/i18n';
import { toolPayloadText } from '@/shared/lib/toolPayloadText';
import { CodeDebugArtifact, CodeDebugProjectContext } from '@/shared/ui/CodeDebugArtifact';

import { extractToolArtifactRefs, type ToolArtifactRef } from '../lib/toolArtifactRefs';
import type { CodePhaseSummary } from '../lib/codeNodeGrouping';
import { fanoutMemberFallbackInput, fanoutMemberFallbackOutput } from '../lib/fanoutMemberDetails';
import { useTraceStepDetail } from '../model/traceStepDetail';

import { HtmlPreviewModal, type HtmlPreviewSource } from './attachments/HtmlPreviewModal';
import { CodePhasesBreakdown } from './CodePhasesBreakdown';
import { ToolModalPane } from './ToolModalPane';

/** @public Props for `ToolModal`. */
export interface ToolModalProps {
  /** Whether the modal is open. */
  readonly open: boolean;
  /** Called when the modal is closed. */
  readonly onClose: () => void;
  /** The tool action data to display. */
  readonly toolAction: {
    readonly name?: string;
    readonly type?: string;
    readonly toolInputs?: unknown;
    readonly toolOutputs?: unknown;
    readonly toolMeta?: Record<string, unknown>;
    readonly content?: string;
    readonly isError?: boolean;
    readonly status?: string;
    /**
     * Set only on a pin rebuilt from a persisted `chat_message_trace_step`
     * row (#951). The listing that rebuilt it is deliberately light, so the
     * body below is fetched for this one row when the modal opens.
     */
    readonly traceStepId?: number;
    readonly traceMessageGroupId?: number;
  };
}

/**
 * `"<type> - <name>"` when the action carries both (baseline
 * `ToolModal.jsx:61`'s two-part title), otherwise whichever half exists.
 */
function toolModalTitle(type: string | undefined, name: string | undefined): string {
  if (type && name) return `${type} - ${name}`;
  return name || type || t('chatMessages.toolModal.defaultTitle', 'Tool Details');
}

const styles = {
  paper: (theme: Theme) => ({
    backgroundColor: theme.vars.palette.role.surface,
    backgroundImage: 'none',
    border: `0.0625rem solid ${theme.vars.palette.role.border}`,
    borderRadius: theme.vars.shape.radiusSm,
    maxWidth: '75rem',
    minHeight: '80vh',
    maxHeight: '90vh',
  }),
  title: (theme: Theme) => ({
    display: 'flex',
    justifyContent: 'space-between',
    alignItems: 'center',
    gap: theme.spacing(3),
    padding: theme.spacing(2, 4),
    backgroundColor: theme.vars.palette.role.bg,
    borderBottom: `0.0625rem solid ${theme.vars.palette.role.border}`,
  }),
  content: (theme: Theme) => ({
    padding: 0,
    display: 'grid',
    gridTemplateColumns: { xs: '1fr', md: '1fr 1fr' },
    columnGap: '0.0625rem',
    backgroundColor: theme.vars.palette.role.surface,
    overflow: 'hidden',
    minHeight: 0,
    flex: 1,
  }),
} as const;

/**
 * `ToolModal` — a wide detail modal for one tool execution, split
 * `INPUT` | `OUTPUT` across two read-only code editors.
 */
export function ToolModal({ open, onClose, toolAction }: ToolModalProps): ReactNode {
  const projectId = useContext(CodeDebugProjectContext);
  const [previewRef, setPreviewRef] = useState<ToolArtifactRef | undefined>(undefined);
  const [artifactError, setArtifactError] = useState<string | undefined>(undefined);
  const ownInput = useMemo(
    () => (open ? toolPayloadText(toolAction.toolInputs) : ''),
    [open, toolAction.toolInputs],
  );
  const ownOutput = useMemo(
    () => (open ? toolPayloadText(toolAction.toolOutputs ?? toolAction.content) : ''),
    [open, toolAction.toolOutputs, toolAction.content],
  );
  // Only a RESTORED pin missing input or output fetches its row detail: a live step
  // carries its body and no traceStepId, so this never fires for one.
  const hasPlaceholderErrorOnly = ownOutput.trim().toLowerCase() === 'error';
  const detail = useTraceStepDetail(
    toolAction,
    open &&
      toolAction.traceStepId !== undefined &&
      (ownInput === '' || ownOutput === '' || hasPlaceholderErrorOnly),
  );
  const inputText = useMemo(() => {
    if (!open) return '';
    const resolvedInput = ownInput === '' && detail !== undefined ? toolPayloadText(detail.toolInputs) : ownInput;
    return resolvedInput || fanoutMemberFallbackInput(toolAction.toolMeta);
  }, [detail, open, ownInput, toolAction.toolMeta]);
  const outputText = useMemo(() => {
    if (!open) return '';
    const resolvedOutput =
      (ownOutput === '' || hasPlaceholderErrorOnly) && detail !== undefined ? detail.output : ownOutput;
    return (
      resolvedOutput ||
      fanoutMemberFallbackOutput(toolAction.toolMeta, toolAction.status, Boolean(toolAction.isError))
    );
  }, [detail, hasPlaceholderErrorOnly, open, ownOutput, toolAction.isError, toolAction.status, toolAction.toolMeta]);
  const artifactRefs = useMemo(
    () => (open ? extractToolArtifactRefs(outputText || toolAction.toolOutputs, toolAction.toolMeta) : []),
    [open, outputText, toolAction.toolOutputs, toolAction.toolMeta],
  );

  const downloadArtifactRef = useCallback(
    (ref: ToolArtifactRef): void => {
      setArtifactError(undefined);
      const config = getConfig();
      if (config.status !== 'ok' || !projectId) {
        setArtifactError(t('features.chatMessages.toolModal.artifactDownloadUnavailable', 'Artifact download is unavailable without project context.'));
        return;
      }
      void downloadAttachmentFromArtifact(
        { baseUrl: config.config.vite_server_url, projectId, filepath: ref.filepath },
        (message) => setArtifactError(message),
      );
    },
    [projectId],
  );

  const handleArtifactChipClick = useCallback(
    (ref: ToolArtifactRef): void => {
      setArtifactError(undefined);
      if (ref.isHtml && projectId) {
        setPreviewRef(ref);
        return;
      }
      downloadArtifactRef(ref);
    },
    [downloadArtifactRef, projectId],
  );

  const previewBucket = previewRef?.bucket;
  const previewFilePath = previewRef?.filePath;
  const previewSource = useMemo<HtmlPreviewSource | undefined>(
    () =>
      projectId && previewBucket !== undefined && previewFilePath !== undefined
        ? { kind: 'artifact', projectId, bucket: previewBucket, filePath: previewFilePath }
        : undefined,
    [projectId, previewBucket, previewFilePath],
  );

  return (
    <>
      <Dialog
        open={open}
        onClose={onClose}
        maxWidth="xl"
        fullWidth
        slotProps={{
          backdrop: { sx: { backgroundColor: 'rgba(6, 9, 18, 0.78)' } },
          paper: { sx: styles.paper },
        }}
      >
        <DialogTitle sx={styles.title}>
          <Typography variant="headingMedium" component="span">{toolModalTitle(toolAction.type, toolAction.name)}</Typography>
          <IconButton
            size="small"
            aria-label={t('common.closeAriaLabel', 'Close')}
            onClick={onClose}
          >
            <CloseIcon />
          </IconButton>
        </DialogTitle>
        <DialogContent sx={styles.content}>
          {open && <CodeDebugArtifact
            value={toolAction.toolMeta?.['code_debug_v1']}
            projectId={projectId}
            scopeKey={JSON.stringify([toolAction.traceMessageGroupId, toolAction.traceStepId])}
          />}
          <ToolModalPane
            caption={t('chatMessages.toolModal.inputCaption', 'INPUT')}
            value={inputText}
            paneId="input"
          />
          <ToolModalPane
            caption={t('chatMessages.toolModal.outputCaption', 'OUTPUT')}
            value={outputText}
            paneId="output"
          />
          {open && Array.isArray(toolAction.toolMeta?.['code_phases_v1']) && (
            <CodePhasesBreakdown phases={toolAction.toolMeta['code_phases_v1'] as readonly CodePhaseSummary[]} />
          )}
          {artifactRefs.length > 0 && (
            <Box
              data-testid="tool-modal-artifact-chips"
              sx={(theme: Theme) => ({
                gridColumn: '1 / -1',
                display: 'flex',
                flexWrap: 'wrap',
                alignItems: 'center',
                gap: 1,
                px: 3,
                py: 1.5,
                backgroundColor: theme.vars.palette.role.surface,
                borderTop: `1px solid ${theme.vars.palette.role.border}`,
              })}
            >
              <Typography variant="labelSmall" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
                {t('features.chatMessages.toolModal.generatedArtifacts', 'Artifacts')}
              </Typography>
              {artifactRefs.map((ref) => (
                <Chip
                  key={ref.key}
                  data-testid="tool-modal-artifact-chip"
                  icon={<AttachFileIcon fontSize="small" />}
                  label={ref.label}
                  size="small"
                  clickable
                  onClick={() => handleArtifactChipClick(ref)}
                  sx={(theme: Theme) => ({
                    borderRadius: theme.vars.shape.radiusSm,
                    backgroundColor: theme.vars.palette.role.elevated,
                    border: `1px solid ${theme.vars.palette.role.border}`,
                    color: theme.vars.palette.role.text,
                  })}
                />
              ))}
              {artifactError && (
                <Typography role="alert" variant="bodySmall" sx={(theme: Theme) => ({ color: theme.vars.palette.role.danger })}>
                  {artifactError}
                </Typography>
              )}
            </Box>
          )}
        </DialogContent>
      </Dialog>
      {previewRef && previewSource && (
        <HtmlPreviewModal
          open
          onClose={() => setPreviewRef(undefined)}
          fileName={previewRef.label}
          source={previewSource}
          onDownload={() => downloadArtifactRef(previewRef)}
        />
      )}
    </>
  );
}
