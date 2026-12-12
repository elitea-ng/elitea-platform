/**
 * Sub-components for `./RunStateDialog.tsx`, split out purely to keep that
 * file under the §3.5 400-line budget (same split rationale as
 * `./RunStateDialog.styles.ts`). Ported from the private components at the
 * top of `apps/elitea-ui/src/[fsd]/features/pipelines/flow-editor/ui/state/
 * RunStateDialog.jsx` (baseline lines 30-151) plus `@/components/
 * PipelineStateViewModal.jsx` (`StateValueModal` below).
 *
 * `StateValueModal`: baseline `PipelineStateViewModal` is a top-level app
 * component (`@/components/PipelineStateViewModal.jsx`), not part of any
 * sub-unit's port scope and not built anywhere in this app — same class of
 * gap as `StyledInputModal`/`AlertDialog` (see `./StateVariableItem.tsx`/
 * `./StateVariableTable.tsx` doc comments). Unlike those two, the baseline
 * itself is a small, self-contained `Dialog`/`DialogTitle`/`DialogContent`
 * composition with no shared abstraction underneath — no in-scope
 * `shared/ui` primitive fits its fixed non-fullscreen sizing any better
 * than reproducing the same three MUI primitives directly, so it is ported
 * as a local, unexported component here rather than forced onto
 * `BaseModal`/`ExpandedViewerModal`.
 */
import type { ReactNode } from 'react';

import Close from '@mui/icons-material/Close';
import ContentCopyIcon from '@mui/icons-material/ContentCopy';
import FullscreenOutlinedIcon from '@mui/icons-material/FullscreenOutlined';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Dialog from '@mui/material/Dialog';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';
import IconButton from '@mui/material/IconButton';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';
import {
  classifyRuntimeFailure,
  refusalCategoryTitle,
  refusalFallbackMessage,
} from '@/shared/lib/runtimeFailure';

import {
  failureBannerCodeSx,
  failureBannerHeaderSx,
  failureBannerMetaSx,
  failureBannerMetaTextSx,
  failureBannerSx,
  runStatusContainerSx,
  runStatusTextSx,
  stateItemViewContainerSx,
  stateItemViewHeaderContainerSx,
  stateItemViewHeaderIconButtonSx,
  stateItemViewSectionSx,
  stateItemViewValueBoxSx,
} from './RunStateDialog.styles';

interface StateItemViewHeaderProps {
  readonly title: string;
  readonly onFullScreen: () => void;
}

function StateItemViewHeader({ title, onFullScreen }: StateItemViewHeaderProps): ReactNode {
  return (
    <Box sx={stateItemViewHeaderContainerSx}>
      <Typography
        variant="labelMedium"
        color="text.default"
      >
        {title}
      </Typography>
      <IconButton
        aria-label={t('pipelines.flowEditor.state.fullScreenView', 'Full screen view')}
        sx={stateItemViewHeaderIconButtonSx}
        onClick={onFullScreen}
      >
        <FullscreenOutlinedIcon fontSize="small" />
      </IconButton>
    </Box>
  );
}

export interface StateItemViewProps {
  readonly onFullScreen: (name: string, value: unknown) => void;
  readonly name: string;
  readonly valueBefore: unknown;
  readonly valueAfter: unknown;
  /** The last step of a finished run: the second value is the run's final state, and is labelled so (#6883). */
  readonly isFinal?: boolean;
}

/**
 * The conversation keys the run state does not record (#3543). The runtime
 * leaves them out of every step's state on purpose (size, and what the
 * conversation holds), so the dialog says that rather than showing two empty
 * boxes that read as "the step cleared it".
 */
const UNRECORDED_STATE_KEYS: ReadonlySet<string> = new Set(['messages', 'chat_history']);

export function StateItemView({ onFullScreen, name, valueBefore, valueAfter, isFinal = false }: StateItemViewProps): ReactNode {
  // Only when neither side holds a value: a State modifier may set one of these keys itself.
  if (UNRECORDED_STATE_KEYS.has(name) && valueBefore === undefined && valueAfter === undefined) {
    return (
      <Typography variant="bodySmall" color="text.secondary" data-testid="run-state-unrecorded">
        {t('pipelines.flowEditor.state.notRecorded', 'The conversation messages are not recorded in the run state, so a step shows no value for them.')}
      </Typography>
    );
  }
  const afterTitle = isFinal
    ? t('pipelines.flowEditor.state.finalState', 'Final state')
    : t('pipelines.flowEditor.state.after', 'After');
  return (
    <Box sx={stateItemViewContainerSx}>
      <Box sx={stateItemViewSectionSx}>
        <StateItemViewHeader
          title={t('pipelines.flowEditor.state.before', 'Before')}
          onFullScreen={() => onFullScreen(name, valueBefore)}
        />
        <Box sx={stateItemViewValueBoxSx}>{JSON.stringify(valueBefore)}</Box>
      </Box>
      <Box sx={stateItemViewSectionSx}>
        <StateItemViewHeader
          title={afterTitle}
          onFullScreen={() => onFullScreen(name, valueAfter)}
        />
        <Box sx={stateItemViewValueBoxSx}>{JSON.stringify(valueAfter)}</Box>
      </Box>
    </Box>
  );
}

export interface RunFailureBannerProps {
  readonly failureCode: string | undefined;
  readonly rawMessage: string | undefined;
  readonly supportRef: string | undefined;
}

export function RunFailureBanner({ failureCode, rawMessage, supportRef }: RunFailureBannerProps): ReactNode {
  if (!rawMessage && !failureCode && !supportRef) return null;
  const classification = classifyRuntimeFailure(failureCode);
  const message =
    classification.kind === 'refusal' && (!rawMessage || rawMessage === failureCode)
      ? refusalFallbackMessage(classification.category)
      : rawMessage;
  const title =
    classification.kind === 'refusal'
      ? refusalCategoryTitle(classification.category)
      : t('pipelines.flowEditor.state.runFailedTitle', 'Pipeline run failed');

  return (
    <Alert
      severity={classification.kind === 'refusal' ? 'warning' : 'error'}
      sx={failureBannerSx}
      data-testid="pipeline-run-details-error-banner"
    >
      <Box sx={failureBannerHeaderSx}>
        <Typography variant="labelMedium">{title}</Typography>
        {failureCode && (
          <Typography
            variant="bodySmall"
            sx={failureBannerCodeSx}
            data-testid="pipeline-run-details-error-code"
          >
            {failureCode}
          </Typography>
        )}
      </Box>
      {message && (
        <Typography variant="bodySmall" component="p">
          {message}
        </Typography>
      )}
      {supportRef && (
        <Box sx={failureBannerMetaSx}>
          <Typography
            variant="bodySmall"
            sx={failureBannerMetaTextSx}
            data-testid="pipeline-run-details-error-support-ref"
          >
            {t('pipelines.flowEditor.state.supportRefLabel', 'Support ref: {{ref}}', {
              ref: supportRef,
            })}
          </Typography>
          <Button
            size="small"
            startIcon={<ContentCopyIcon fontSize="inherit" />}
            onClick={() => {
              void handleCopy(supportRef);
            }}
            data-testid="pipeline-run-details-copy-support-ref"
          >
            {t('pipelines.flowEditor.state.copySupportRef', 'Copy ref')}
          </Button>
        </Box>
      )}
    </Alert>
  );
}

export interface RunStatusProps {
  readonly status: string;
}

export function RunStatus({ status }: RunStatusProps): ReactNode {
  return (
    <Box sx={runStatusContainerSx(status)}>
      <Typography
        component="div"
        variant="labelSmall"
        sx={runStatusTextSx(status)}
      >
        {status}
      </Typography>
    </Box>
  );
}

export interface StateValueModalProps {
  readonly open: boolean;
  readonly onClose: () => void;
  readonly label: string | undefined;
  readonly value: unknown;
}

export function StateValueModal({ open, onClose, label, value }: StateValueModalProps): ReactNode {
  return (
    <Dialog
      open={open}
      onClose={onClose}
      slotProps={{ paper: { sx: stateValueModalPaperSx } }}
    >
      <DialogTitle
        variant="headingMedium"
        color="text.secondary"
        sx={stateValueModalTitleSx}
      >
        <Box sx={stateValueModalTitleRowSx}>
          {label}
          <IconButton
            aria-label={t('pipelines.flowEditor.state.close', 'Close')}
            sx={stateItemViewHeaderIconButtonSx}
            onClick={onClose}
          >
            <Close fontSize="small" />
          </IconButton>
        </Box>
      </DialogTitle>
      <DialogContent sx={stateValueModalContentSx}>{JSON.stringify(value)}</DialogContent>
    </Dialog>
  );
}

const stateValueModalPaperSx: SxProps<Theme> = (theme: Theme) => ({
  background: theme.vars.palette.background.tabPanel,
  borderRadius: theme.vars.shape.radiusLg,
  border: `.0625rem solid ${theme.vars.palette.border.lines}`,
  boxShadow: theme.vars.palette.boxShadow.default,
  margin: 0,
  maxWidth: '90vw',
  height: 'calc(100vh - 10rem)',
});

const stateValueModalTitleSx: SxProps<Theme> = (theme: Theme) => ({
  height: '3.75rem',
  padding: `${theme.spacing(2)} ${theme.spacing(4)}`,
});

const stateValueModalTitleRowSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'row',
  justifyContent: 'space-between',
  alignItems: 'center',
};

const stateValueModalContentSx: SxProps<Theme> = (theme: Theme) => ({
  padding: `${theme.spacing(2)} ${theme.spacing(4)}`,
  width: '80vw',
  maxWidth: '56.25rem',
  height: 'calc(100vh - 13.75rem)',
  borderTop: `.0625rem solid ${theme.vars.palette.border.lines}`,
  background: theme.vars.palette.background.showContextDialog,
  overflowY: 'auto',
  display: 'flex',
  flexDirection: 'column',
  gap: theme.spacing(2),
});
