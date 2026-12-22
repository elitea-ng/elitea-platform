/** One dataset case, read-only. */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import TextField from '@mui/material/TextField';
import type { SxProps, Theme } from '@mui/material/styles';

import type { EvalDatasetCase } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

const detailsSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2, paddingTop: 1 };

interface CaseDetailsModalProps {
  readonly datasetCase: EvalDatasetCase | undefined;
  readonly onClose: () => void;
}

/** Legacy issue 6700 part 3: the case, read-only. No Save, no Cancel. */
export function CaseDetailsModal({ datasetCase, onClose }: CaseDetailsModalProps): ReactNode {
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
          </Box>
        )
      }
    />
  );
}
