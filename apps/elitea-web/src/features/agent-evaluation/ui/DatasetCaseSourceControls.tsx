/** The two other ways to add a case: a file (issue 4138) and a chat turn (issue 4139). */
import { useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import type { EvalDatasetCase } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { ChatTurnsDialog } from './ChatTurnsDialog';
import { ImportCasesButton } from './ImportCasesButton';
import type { AgentId } from '@elitea/client-core/ids';

const rowSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', gap: 1 };

/** Where a stored case came from, as the row shows it. */
export function caseSourceLabel(source: EvalDatasetCase['source_type']): string {
  if (source === 'import') return t('features.agentEvaluation.cases.sourceImport', 'Import');
  if (source === 'conversation') return t('features.agentEvaluation.cases.sourceChats', 'Chats');
  return t('features.agentEvaluation.cases.sourceManual', 'Manual');
}

export interface DatasetCaseSourceControlsProps {
  readonly projectId: string | undefined;
  readonly datasetId: string;
  readonly applicationId: AgentId | undefined;
  /** The caller may read chats; the turn list needs that as well as the dataset update. */
  readonly canReadChats: boolean;
}

export function DatasetCaseSourceControls(props: DatasetCaseSourceControlsProps): ReactNode {
  const { projectId, datasetId, applicationId, canReadChats } = props;
  const [isTurnsOpen, setTurnsOpen] = useState(false);
  return (
    <Box sx={rowSx}>
      <ImportCasesButton projectId={projectId} datasetId={datasetId} />
      {canReadChats && applicationId !== undefined && (
        <>
          <BaseBtn variant="secondary" data-testid="dataset-turns-open" onClick={() => setTurnsOpen(true)}>
            {t('features.agentEvaluation.turns.open', 'From chats & runs')}
          </BaseBtn>
          {isTurnsOpen && (
            <ChatTurnsDialog
              projectId={projectId}
              applicationId={applicationId}
              datasetId={datasetId}
              onClose={() => setTurnsOpen(false)}
            />
          )}
        </>
      )}
    </Box>
  );
}
