/**
 * Import file (issue 4138): one CSV or JSON file, one case for each row.
 *
 * The dialog states the format before the file picker opens. The SERVER reads
 * the file and applies every limit; its refusal names the row, so it is shown
 * as it is and the dialog stays open for the next attempt.
 */
import { useRef, useState, type ChangeEvent, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';

import { evaluationErrorSentence } from '../lib/evaluationError';
import { useCaseSourceMutations } from '../model/useEvalAuthoring';
import { secondaryTextSx } from './secondaryText';

const columnSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', alignItems: 'flex-start', gap: 2 };

export interface ImportCasesButtonProps {
  readonly projectId: string | undefined;
  readonly datasetId: string;
}

export function ImportCasesButton({ projectId, datasetId }: ImportCasesButtonProps): ReactNode {
  const inputRef = useRef<HTMLInputElement>(null);
  const [open, setOpen] = useState(false);
  const [file, setFile] = useState<File>();
  const { importFile } = useCaseSourceMutations(projectId, datasetId);

  const openDialog = (): void => {
    importFile.reset();
    setFile(undefined);
    setOpen(true);
  };
  const handleFile = (event: ChangeEvent<HTMLInputElement>): void => {
    const selected = event.target.files?.[0];
    // Cleared, so the same file can be selected again after it is corrected.
    event.target.value = '';
    if (selected === undefined) return;
    importFile.reset();
    setFile(selected);
  };
  const handleImport = (): void => {
    if (file !== undefined) importFile.mutate(file, { onSuccess: () => setOpen(false) });
  };

  return (
    <>
      <BaseBtn variant="secondary" data-testid="dataset-import-open" onClick={openDialog}>
        {t('features.agentEvaluation.import.open', 'Import file')}
      </BaseBtn>
      <BaseModal
        open={open}
        variant="complex"
        data-testid="dataset-import-dialog"
        title={t('features.agentEvaluation.import.title', 'Import cases')}
        onClose={() => setOpen(false)}
        onConfirm={handleImport}
        actions={{
          confirmText: t('features.agentEvaluation.import.confirm', 'Import'),
          confirming: importFile.isPending,
          confirmDisabled: file === undefined,
        }}
        content={
          <Box sx={columnSx}>
            <Typography variant="bodyMedium">
              {t(
                'features.agentEvaluation.import.formats',
                'Supported formats: CSV, JSON. A CSV file has a header row with the columns input and expected_output. A JSON file is a list of objects with the same two fields. The expected answer is optional.',
              )}
            </Typography>
            <Typography variant="bodyMedium" sx={secondaryTextSx}>
              {t(
                'features.agentEvaluation.import.allOrNothing',
                'Each row becomes one case. If one row cannot be imported, no case is added.',
              )}
            </Typography>
            <BaseBtn variant="secondary" disabled={importFile.isPending} onClick={() => inputRef.current?.click()}>
              {t('features.agentEvaluation.import.select', 'Select file')}
            </BaseBtn>
            <input
              ref={inputRef}
              hidden
              type="file"
              accept=".csv,.json,text/csv,application/json"
              data-testid="dataset-import-input"
              onChange={handleFile}
            />
            {file !== undefined && <Typography variant="bodyMedium">{file.name}</Typography>}
            {importFile.isError && (
              <Typography role="alert" variant="bodyMedium" component="p" color="error" data-testid="dataset-import-error">
                {evaluationErrorSentence(importFile.error)}
              </Typography>
            )}
          </Box>
        }
      />
    </>
  );
}
