/**
 * Build with AI (issue 4137): drafts of dimensions from the instructions of the
 * SAVED agent version.
 *
 * The draft request stores nothing. Save writes each selected draft through
 * the same create route as a dimension typed by hand. A draft that was saved
 * leaves the list, and one that was refused stays with its reason, so a second
 * Save never writes the first ones twice.
 */
import { useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { EvalDimensionDrafts } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

import { draftToForm } from '../lib/dimensionDraft';
import { toWriteInput, validateDimensionForm } from '../lib/dimensionForm';
import { evaluationErrorSentence } from '../lib/evaluationError';
import { useDraftDimensions } from '../model/useEvalAuthoring';
import { useEvalDimensionMutations } from '../model/useEvalDimensions';
import { DimensionDraftList, type DimensionDraftItem } from './DimensionDraftList';
import { secondaryTextSx } from './secondaryText';
import type { AgentId, VersionId } from '@elitea/client-core/ids';

const columnSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2 };
const progressSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1 };

interface RequestStepProps {
  readonly description: string;
  readonly isGenerating: boolean;
  readonly onChange: (description: string) => void;
}

function RequestStep({ description, isGenerating, onChange }: RequestStepProps): ReactNode {
  return (
    <>
      <Typography variant="bodyMedium">
        {t(
          'features.agentEvaluation.build.intro',
          'The model reads the instructions of the saved agent version and drafts scoring dimensions. Changes you have not saved are not read. Nothing is added to the library until you select drafts and save them.',
        )}
      </Typography>
      <TextField
        fullWidth
        multiline
        minRows={3}
        disabled={isGenerating}
        label={t('features.agentEvaluation.build.prompt', 'What do you want to measure? (optional)')}
        value={description}
        slotProps={{ htmlInput: { maxLength: 4000, 'data-testid': 'build-dimensions-prompt' } }}
        onChange={(event) => onChange(event.target.value)}
      />
      {isGenerating && (
        <Box component="output" sx={progressSx}>
          <CircularProgress size={20} aria-hidden />
          <Typography variant="bodyMedium">
            {t('features.agentEvaluation.build.generating', 'Generating dimension drafts...')}
          </Typography>
        </Box>
      )}
    </>
  );
}

function ReviewNotes({ answer }: { readonly answer: EvalDimensionDrafts | undefined }): ReactNode {
  const dropped = answer?.dropped ?? 0;
  return (
    <>
      <Typography variant="bodyMedium">
        {t('features.agentEvaluation.build.review', 'Review the drafts, then select the ones to save.')}
      </Typography>
      {dropped > 0 && (
        <Typography variant="bodySmall" sx={secondaryTextSx}>
          {t(
            'features.agentEvaluation.build.dropped',
            'Drafts left out because they do not follow the dimension rules: {{count}}',
            { count: dropped },
          )}
        </Typography>
      )}
      {answer?.instructions_truncated === true && (
        <Typography variant="bodySmall" sx={secondaryTextSx}>
          {t(
            'features.agentEvaluation.build.truncated',
            'The instructions are long. The model read only the first 24000 characters.',
          )}
        </Typography>
      )}
    </>
  );
}

export interface BuildDimensionsDialogProps {
  readonly projectId: string | undefined;
  readonly applicationId: AgentId | undefined;
  readonly applicationVersionId: VersionId;
  readonly onClose: () => void;
}

/** Mounted only while it is open, so each opening starts clean. */
export function BuildDimensionsDialog(props: BuildDimensionsDialogProps): ReactNode {
  const { projectId, applicationId, applicationVersionId, onClose } = props;
  const [description, setDescription] = useState('');
  const [drafts, setDrafts] = useState<readonly DimensionDraftItem[]>();
  const [isSaving, setSaving] = useState(false);
  const generate = useDraftDimensions(projectId);
  const { create } = useEvalDimensionMutations(projectId);

  const selected = (drafts ?? []).filter((draft) => draft.isSelected);
  const canSave =
    selected.length > 0 && selected.every((draft) => validateDimensionForm(draft.form, applicationId) === undefined);

  const handleGenerate = (): void =>
    generate.mutate(
      { applicationVersionId, description: description.trim() },
      {
        onSuccess: (answer) =>
          setDrafts(answer.dimensions.map((draft, id) => ({ id, form: draftToForm(draft), isSelected: false }))),
      },
    );

  const handleSave = async (): Promise<void> => {
    setSaving(true);
    const refused = new Map<number, string>();
    // One at a time: the order of the library is the order of the list.
    for (const draft of selected) {
      try {
        await create.mutateAsync(toWriteInput(draft.form, applicationId));
      } catch (error) {
        refused.set(draft.id, evaluationErrorSentence(error));
      }
    }
    setSaving(false);
    if (refused.size === 0) {
      onClose();
      return;
    }
    setDrafts((current) =>
      current
        ?.filter((draft) => !draft.isSelected || refused.has(draft.id))
        .map((draft) => ({ ...draft, error: refused.get(draft.id) })),
    );
  };

  const isReviewing = drafts !== undefined;
  return (
    <BaseModal
      open
      variant="complex"
      data-testid="build-dimensions-dialog"
      title={t('features.agentEvaluation.build.title', 'Build dimensions with AI')}
      // A save in flight must show its result: closing would hide a refusal.
      onClose={() => {
        if (!isSaving) onClose();
      }}
      onConfirm={isReviewing ? () => void handleSave() : handleGenerate}
      actions={{
        confirmText: isReviewing
          ? t('features.agentEvaluation.build.save', 'Save selected')
          : t('features.agentEvaluation.build.generate', 'Generate'),
        confirming: isSaving || generate.isPending,
        confirmDisabled: isReviewing && !canSave,
      }}
      content={
        <Box sx={columnSx}>
          {drafts === undefined ? (
            <RequestStep description={description} isGenerating={generate.isPending} onChange={setDescription} />
          ) : (
            <>
              <ReviewNotes answer={generate.data} />
              <DimensionDraftList
                drafts={drafts}
                applicationId={applicationId}
                isSaving={isSaving}
                onChange={(next) => setDrafts(drafts.map((draft) => (draft.id === next.id ? next : draft)))}
              />
            </>
          )}
          {generate.isError && (
            <Typography role="alert" variant="bodyMedium" component="p" color="error" data-testid="build-dimensions-error">
              {evaluationErrorSentence(generate.error)}
            </Typography>
          )}
        </Box>
      }
    />
  );
}
