import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { visuallyHidden } from '@/shared/lib/visuallyHidden';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';

import type { PipelineDraftResult } from '../model/pipelineDraft';
import { useDraftDialog, type DraftDialog, type DraftDialogInput } from '../model/useDraftDialog';
import { ModelText } from './ModelText';
import { PipelineDraftInput } from './PipelineDraftInput';
import { PipelineDraftReview } from './PipelineDraftReview';

/**
 * Build with AI and Edit with AI for a pipeline (ADR-0037 amendment 1): the
 * agent's Build with AI dialog for a pipeline, on the same draft stream.
 *
 * The click only asks. A draft is reviewed, and "Apply to Editor" writes it
 * into the editor's UNSAVED buffer (`applyPipelineDraftToEditor`); this dialog
 * has no save call at all. Closing it by any route aborts the request in flight
 * and drops what it would have returned.
 */
export interface PipelineDraftDialogProps extends Omit<DraftDialogInput, 'onClose'> {
  readonly open: boolean;
  readonly onClose: () => void;
}

const STREAM_TAIL = 1200;

function Progress({ text }: { readonly text: string }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5, paddingY: 2 }} data-testid="draft-progress">
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
        <CircularProgress size={18} />
        <Typography variant="bodyMedium" color="text.secondary">
          {t('widgets.pipelineAiDraft.generating', 'Drafting your pipeline...')}
        </Typography>
      </Box>
      {text !== '' && <ModelText data-testid="draft-stream">{text.length > STREAM_TAIL ? `…${text.slice(-STREAM_TAIL)}` : text}</ModelText>}
    </Box>
  );
}

function ReviewStep({ dialog, draft }: { readonly dialog: DraftDialog; readonly draft: PipelineDraftResult }): ReactNode {
  return (
    <>
      <PipelineDraftReview draft={draft} baseInstructions={dialog.pinnedSaved} acknowledgements={dialog.acknowledgements} />
      {dialog.stale && (
        <Alert severity="error" sx={{ marginTop: 1 }} data-testid="draft-stale">
          {t('widgets.pipelineAiDraft.stale', 'The saved pipeline is not the one this draft was made for: it was changed, or you opened another version. This draft cannot be applied. Go back to the prompt and generate it again.')}
        </Alert>
      )}
      {dialog.applyFailed && (
        <Alert severity="error" sx={{ marginTop: 1 }} data-testid="draft-apply-failed">
          {t('widgets.pipelineAiDraft.applyFailed', 'The editor could not take this draft. Nothing was changed.')}
        </Alert>
      )}
    </>
  );
}

function ReviewActions({ dialog, draft }: { readonly dialog: DraftDialog; readonly draft: PipelineDraftResult }): ReactNode {
  const unticked = !dialog.acknowledgements.allOf(draft.reach.map((item) => item.id));
  const blocked = unticked || dialog.stale;
  return (
    <>
      <Typography variant="bodySmall" color="text.secondary" sx={{ flex: 1 }}>
        {unticked
          ? t('widgets.pipelineAiDraft.applyBlocked', 'Tick every item above to continue.')
          : t('widgets.pipelineAiDraft.applyNote', 'Apply to Editor changes the editor only. Nothing is saved until you save the pipeline.')}
      </Typography>
      <BaseBtn variant="secondary" onClick={dialog.request.reset}>
        {t('features.agents.generateAgentModal.backToPrompt', 'Back to prompt')}
      </BaseBtn>
      <BaseBtn variant="contained" color="primary" disabled={blocked} onClick={() => dialog.apply(draft)} data-testid="draft-apply">
        {t('widgets.pipelineAiDraft.apply', 'Apply to Editor')}
      </BaseBtn>
    </>
  );
}

function InputStep({ dialog, mode }: { readonly dialog: DraftDialog; readonly mode: PipelineDraftDialogProps['mode'] }): ReactNode {
  const { state } = dialog.request;
  return (
    <PipelineDraftInput
      mode={mode}
      description={dialog.description}
      onDescriptionChange={dialog.setDescription}
      onSubmit={() => void dialog.generate()}
      hasUnsavedEdits={dialog.editor.hasUnsavedEdits}
      unsavedAcknowledged={dialog.unsavedAcknowledged}
      onUnsavedAcknowledgedChange={dialog.setUnsavedAcknowledged}
      selectionNeeded={dialog.selectionNeeded}
      selectedNodeIds={dialog.sentNodeIds}
      leftOutNodeIds={dialog.leftOutNodeIds}
      revisionUnavailable={dialog.revisionUnavailable}
      failure={state.phase === 'failed' ? state.failure : undefined}
    />
  );
}

/** Progress and result for a screen reader: the live region is there from the start, so what is put into it is read out. */
function statusText(phase: DraftDialog['request']['state']['phase']): string {
  if (phase === 'streaming') return t('widgets.pipelineAiDraft.status.generating', 'Drafting your pipeline. Please wait.');
  if (phase === 'review') return t('widgets.pipelineAiDraft.status.ready', 'The draft is ready. Review it before you apply it.');
  return '';
}

export function PipelineDraftDialog({ open, onClose, mode, ...input }: PipelineDraftDialogProps): ReactNode {
  const dialog = useDraftDialog({ ...input, mode, onClose });
  const { state } = dialog.request;
  const title = mode === 'build' ? t('features.agents.generateAgentModal.title', 'Build with AI') : t('features.agents.aiEdit.button', 'Edit with AI');

  let content: ReactNode = <InputStep dialog={dialog} mode={mode} />;
  let actions: ReactNode = (
    <BaseBtn variant="contained" color="primary" disabled={!dialog.canGenerate} onClick={() => void dialog.generate()} data-testid="draft-generate">
      {t('features.agents.generateAgentModal.generate', 'Generate')}
    </BaseBtn>
  );
  if (state.phase === 'streaming') {
    content = <Progress text={state.text} />;
    actions = (
      <BaseBtn variant="secondary" onClick={dialog.close}>
        {t('common.cancel', 'Cancel')}
      </BaseBtn>
    );
  } else if (state.phase === 'review') {
    content = <ReviewStep dialog={dialog} draft={state.draft} />;
    actions = <ReviewActions dialog={dialog} draft={state.draft} />;
  }
  content = (
    <>
      <Box component="output" data-testid="draft-status" sx={visuallyHidden}>
        {statusText(state.phase)}
      </Box>
      {content}
    </>
  );
  return <BaseModal open={open} title={title} onClose={dialog.close} content={content} actions={{ node: actions }} data-testid="pipeline-draft-dialog" />;
}
