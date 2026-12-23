/**
 * One dataset case. The text is read-only; the expected tool path (issue 4135)
 * is editable by someone who may edit the dataset.
 */
import { useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { EvalDatasetCase, EvalExpectedPath } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';

import { formToPath, pathFormError, pathToForm, type ExpectedPathForm } from '../lib/expectedPath';
import { ExpectedPathFields } from './ExpectedPathFields';

const detailsSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2, paddingTop: 1 };

interface CaseDetailsModalProps {
  readonly datasetCase: EvalDatasetCase | undefined;
  readonly canEdit?: boolean;
  readonly isSaving?: boolean;
  /** The server's reason, when the last save of the rules was refused. */
  readonly saveError?: string | undefined;
  readonly onSavePath?: (path: EvalExpectedPath | null) => void;
  readonly onClose: () => void;
}

/** The rules of one case. Keyed by the case and its last write, so a save re-seeds the form. */
function PathSection({
  datasetCase,
  canEdit,
  isSaving,
  saveError,
  onSavePath,
}: {
  readonly datasetCase: EvalDatasetCase;
  readonly canEdit: boolean;
  readonly isSaving: boolean;
  readonly saveError: string | undefined;
  readonly onSavePath: ((path: EvalExpectedPath | null) => void) | undefined;
}): ReactNode {
  const [form, setForm] = useState<ExpectedPathForm>(() => pathToForm(datasetCase.expected_path));
  const unchanged = JSON.stringify(formToPath(form)) === JSON.stringify(datasetCase.expected_path ?? null);
  return (
    <>
      <ExpectedPathFields form={form} disabled={!canEdit} onChange={setForm} />
      {canEdit && (
        <BaseBtn
          variant="contained"
          data-testid="case-path-save"
          disabled={isSaving || unchanged || pathFormError(form) !== undefined}
          onClick={() => onSavePath?.(formToPath(form))}
        >
          {t('features.agentEvaluation.path.save', 'Save expected path')}
        </BaseBtn>
      )}
      {saveError !== undefined && (
        <Typography role="alert" variant="bodySmall" color="error" data-testid="case-path-save-error">
          {saveError}
        </Typography>
      )}
    </>
  );
}

/** Legacy issue 6700 part 3: the case. Its text has no Save; the expected path has its own. */
export function CaseDetailsModal({
  datasetCase,
  canEdit = false,
  isSaving = false,
  saveError,
  onSavePath,
  onClose,
}: CaseDetailsModalProps): ReactNode {
  const variables = datasetCase?.variables ?? {};
  const hasVariables = Object.keys(variables).length > 0;
  return (
    <BaseModal
      open={datasetCase !== undefined}
      variant="complex"
      data-testid="dataset-case-details"
      title={t('features.agentEvaluation.cases.detailsTitle', 'Case details')}
      onClose={onClose}
      content={
        datasetCase !== undefined && (
          <Box sx={detailsSx}>
            <TextField
              fullWidth
              multiline
              disabled
              label={t('features.agentEvaluation.cases.inputLabel', 'What the agent is asked')}
              value={datasetCase.input}
              slotProps={{ htmlInput: { 'data-testid': 'dataset-case-details-input' } }}
            />
            <TextField
              fullWidth
              multiline
              disabled
              label={t('features.agentEvaluation.cases.expectedLabel', 'Expected answer (optional)')}
              value={datasetCase.expected_output ?? ''}
              placeholder={t('features.agentEvaluation.cases.noExpected', 'No expected answer stated')}
              slotProps={{
                inputLabel: { shrink: true },
                htmlInput: { 'data-testid': 'dataset-case-details-expected' },
              }}
            />
            {hasVariables && (
              <TextField
                fullWidth
                multiline
                disabled
                label={t('features.agentEvaluation.cases.variablesLabel', 'Variables')}
                value={JSON.stringify(variables, null, 2)}
                slotProps={{ htmlInput: { 'data-testid': 'dataset-case-details-variables' } }}
              />
            )}
            <PathSection
              key={`${datasetCase.id}:${datasetCase.updated_at ?? ''}`}
              datasetCase={datasetCase}
              canEdit={canEdit}
              isSaving={isSaving}
              saveError={saveError}
              onSavePath={onSavePath}
            />
          </Box>
        )
      }
    />
  );
}
