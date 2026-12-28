/**
 * "Approve all" for the memory a restore wrote (issue 3920). Restored memory
 * waits in the review queue of each agent. The button approves what this
 * restore wrote in every agent the person may approve for; the rest stays for
 * the owner of the agent, on the Memory tab.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { useApproveRestoredMemory } from '../api/backupApi';
import { FaultNotice } from './FaultNotice';

export interface ApproveRestoredMemoryProps {
  readonly projectId: string;
  readonly restoreId: string;
  /** How many entries the restore wrote as pending. */
  readonly pending: number;
}

export function ApproveRestoredMemory({ projectId, restoreId, pending }: ApproveRestoredMemoryProps): ReactNode {
  const approve = useApproveRestoredMemory(projectId, restoreId);
  return (
    <Box sx={columnSx} data-testid="restore-approve-memory">
      <Typography variant="bodySmall" sx={mutedSx}>
        {t('projectBackup.memory.pending', '{{count}} memory entries wait for approval. An agent does not read them before they are approved.', { count: pending })}
      </Typography>
      <BaseBtn variant="secondary" onClick={() => approve.mutate()} disabled={approve.isPending || approve.isSuccess} data-testid="restore-approve-all">
        {t('projectBackup.memory.approveAll', 'Approve all')}
      </BaseBtn>
      {approve.isSuccess ? (
        <Typography variant="bodySmall" component="output" data-testid="restore-approve-done">
          {approve.data > 0
            ? t('projectBackup.memory.approved', '{{count}} memory entries approved.', { count: approve.data })
            : t('projectBackup.memory.nothingApproved', 'Nothing was left for you to approve. The owner of an agent approves its entries on the Memory tab.')}
        </Typography>
      ) : null}
      {approve.isError ? <FaultNotice error={approve.error} fallback={t('projectBackup.memory.failed', 'The memory could not be approved.')} /> : null}
    </Box>
  );
}

const columnSx = { display: 'flex', flexDirection: 'column', gap: 1, alignItems: 'flex-start' } as const;
const mutedSx = { color: 'role.textMuted' } as const;
