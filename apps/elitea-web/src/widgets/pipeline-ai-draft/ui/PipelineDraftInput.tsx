import type { KeyboardEvent, ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import type { DraftStreamFailure } from '@elitea/client-core/agent-builder';

import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';

import { markInvisible } from '../model/invisibleText';

import type { PipelineDraftMode } from '../model/pipelineDraft';
import { DraftFailureNotice } from './DraftFailureNotice';

/**
 * The first step of the dialog: the request, what the click will do, and what
 * the person has to know before it. Three things are said here on purpose: the
 * editor's unsaved edits (which a draft would replace), the nodes a large
 * pipeline needs selected, and the limits of a click.
 */
export interface PipelineDraftInputProps {
  readonly mode: PipelineDraftMode;
  readonly description: string;
  readonly onDescriptionChange: (value: string) => void;
  readonly onSubmit: () => void;
  readonly hasUnsavedEdits: boolean;
  readonly unsavedAcknowledged: boolean;
  readonly onUnsavedAcknowledgedChange: (value: boolean) => void;
  /** Edit only: the pipeline is above the size that goes whole, so the nodes to change must be selected. */
  readonly selectionNeeded: boolean;
  /** The selected nodes the saved version has: what is sent. */
  readonly selectedNodeIds: readonly string[];
  /** Selected on the canvas but not in the saved version: left out. */
  readonly leftOutNodeIds: readonly string[];
  /** Edit only: the browser cannot compute the revision of the saved version (it needs a secure page). */
  readonly revisionUnavailable: boolean;
  readonly failure?: DraftStreamFailure | undefined;
}

function focusField(element: HTMLTextAreaElement | HTMLInputElement | null): void {
  element?.focus();
}

function SelectionNote({ selectedNodeIds, leftOutNodeIds }: { readonly selectedNodeIds: readonly string[]; readonly leftOutNodeIds: readonly string[] }): ReactNode {
  const leftOut =
    leftOutNodeIds.length > 0 ? (
      <Typography variant="bodySmall" data-testid="draft-selection-left-out">
        {t('widgets.pipelineAiDraft.selection.leftOut', 'Not in the saved version, so they are not sent: {{nodes}}', { nodes: markInvisible(leftOutNodeIds.join(', ')) })}
      </Typography>
    ) : null;
  if (selectedNodeIds.length === 0) {
    return (
      <Alert severity="info" data-testid="draft-selection-needed">
        <Typography variant="bodyMedium">
          {t(
            'widgets.pipelineAiDraft.selection.needed',
            'This pipeline is large, so the model needs to know which nodes to work on. Close this window, select the nodes on the canvas (click a node, or hold Shift and click several), then open Edit with AI again. Only nodes that are in the saved version count.',
          )}
        </Typography>
        {leftOut}
      </Alert>
    );
  }
  return (
    <Alert severity="info" data-testid="draft-selection-used">
      <Typography variant="bodyMedium">
        {t(
          'widgets.pipelineAiDraft.selection.used',
          'The model will see these nodes in full: {{nodes}}. It also sees the nodes right before and after them in full, unless all of that is too much text to send; then only the nodes you selected go in full. Every other node is sent as one line.',
          { nodes: markInvisible(selectedNodeIds.join(', ')) },
        )}
      </Typography>
      {leftOut}
    </Alert>
  );
}

function UnsavedNote(props: Pick<PipelineDraftInputProps, 'mode' | 'unsavedAcknowledged' | 'onUnsavedAcknowledgedChange'>): ReactNode {
  return (
    <Alert severity="warning" data-testid="draft-unsaved-warning">
      <Typography variant="bodyMedium">
        {props.mode === 'edit'
          ? t(
              'widgets.pipelineAiDraft.unsaved.edit',
              'The editor has changes that are not saved. Edit with AI works on the saved version, so the draft does not include your unsaved changes. If you apply the draft, it replaces them.',
            )
          : t('widgets.pipelineAiDraft.unsaved.build', 'The editor has content that is not saved. If you apply the draft, it replaces it.')}
      </Typography>
      <FormControlLabel
        label={t('widgets.pipelineAiDraft.unsaved.acknowledge', 'Replace my unsaved changes if I apply the draft')}
        control={<BaseCheckbox checked={props.unsavedAcknowledged} onChange={(_, checked) => props.onUnsavedAcknowledgedChange(checked)} />}
      />
    </Alert>
  );
}

export function PipelineDraftInput(props: PipelineDraftInputProps): ReactNode {
  const { mode, description, onDescriptionChange, onSubmit } = props;
  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>): void => {
    // Enter that confirms an IME composition (Japanese, Chinese, Korean) is not a submit.
    if (event.nativeEvent.isComposing || event.key === 'Process') return;
    if (event.key === 'Enter' && !event.shiftKey) {
      event.preventDefault();
      onSubmit();
    }
  };
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5, minHeight: '16rem' }}>
      {props.hasUnsavedEdits && <UnsavedNote mode={mode} unsavedAcknowledged={props.unsavedAcknowledged} onUnsavedAcknowledgedChange={props.onUnsavedAcknowledgedChange} />}
      {mode === 'edit' && props.selectionNeeded && <SelectionNote selectedNodeIds={props.selectedNodeIds} leftOutNodeIds={props.leftOutNodeIds} />}
      {mode === 'edit' && props.revisionUnavailable && (
        <Alert severity="error" data-testid="draft-secure-page">
          {t('widgets.pipelineAiDraft.needsSecurePage', 'Edit with AI needs a secure page (HTTPS) to check that the saved version has not changed.')}
        </Alert>
      )}
      <TextField
        fullWidth
        multiline
        minRows={8}
        maxRows={14}
        value={description}
        onChange={(event) => onDescriptionChange(event.target.value)}
        onKeyDown={onKeyDown}
        inputRef={focusField}
        placeholder={
          mode === 'build'
            ? t('widgets.pipelineAiDraft.buildPlaceholder', 'Describe the pipeline: what it does, step by step, and what it needs.')
            : t('widgets.pipelineAiDraft.editPlaceholder', 'Describe the change you want to the saved pipeline.')
        }
        variant="standard"
        slotProps={{
          input: { disableUnderline: true },
          htmlInput: { 'aria-label': t('widgets.pipelineAiDraft.requestLabel', 'Your request') },
        }}
      />
      <Typography variant="bodySmall" color="text.secondary" data-testid="draft-limits">
        {t(
          'widgets.pipelineAiDraft.limits',
          'The model makes at most two tries for each click. Nothing is saved until you save the pipeline. The model does not write HTTP or database nodes.',
        )}
      </Typography>
      {props.failure !== undefined && <DraftFailureNotice failure={props.failure} />}
    </Box>
  );
}
