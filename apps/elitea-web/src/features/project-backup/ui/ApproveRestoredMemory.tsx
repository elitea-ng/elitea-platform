/**
 * "Approve all" for the memory a restore wrote (issue 3920). Restored memory
 * waits in the review queue of each agent. The server names the agents the
 * person may approve for (`pending_memory_agents` on the read of the restore);
 * the button approves what this restore wrote in those agents only. The rest
 * stays for the owner of the agent, on the Memory tab.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { useApproveRestoredMemory, useRestoreJob, type PendingMemoryAgent } from '../api/backupApi';
import { FaultNotice } from './FaultNotice';

export interface ApproveRestoredMemoryProps {
  /** The project the restored agents are in. */
  readonly projectId: string;
  /** The project the restore is read from (where it is listed). */
  readonly readProjectId: string;
  readonly restoreId: string;
  /** How many entries the restore wrote as pending. */
  readonly pending: number;
}

function AgentLines({ agents }: { readonly agents: readonly PendingMemoryAgent[] }): ReactNode {
  if (agents.length === 0) return null;
  return (
    <Box component="ul" sx={listSx} data-testid="restore-approve-agents">
      {agents.map((agent) => (
        <Typography key={agent.id} component="li" variant="bodySmall">
          {t('projectBackup.memory.agentLine', '{{name}}: {{count}} waiting', { name: agent.name, count: agent.count })}
        </Typography>
      ))}
    </Box>
  );
}

function ApprovalAnswer({ approve, none }: { readonly approve: ReturnType<typeof useApproveRestoredMemory>; readonly none: boolean }): ReactNode {
  if (approve.isError) return <FaultNotice error={approve.error} fallback={t('projectBackup.memory.failed', 'The memory could not be approved.')} />;
  if (approve.isSuccess) {
    return (
      <Typography variant="bodySmall" component="output" data-testid="restore-approve-done">
        {approve.data > 0
          ? t('projectBackup.memory.approved', '{{count}} memory entries approved.', { count: approve.data })
          : t('projectBackup.memory.nothingApproved', 'Nothing was left for you to approve. The owner of an agent approves its entries on the Memory tab.')}
      </Typography>
    );
  }
  if (!none) return null;
  return (
    <Typography variant="bodySmall" sx={mutedSx} data-testid="restore-approve-none">
      {t('projectBackup.memory.noneForYou', 'None of these agents is yours to approve for. The owner of an agent approves its entries on the Memory tab.')}
    </Typography>
  );
}

export function ApproveRestoredMemory({ projectId, readProjectId, restoreId, pending }: ApproveRestoredMemoryProps): ReactNode {
  const approve = useApproveRestoredMemory(projectId, readProjectId, restoreId);
  const restore = useRestoreJob(readProjectId, restoreId);
  const agents = restore.data?.pending_memory_agents ?? [];
  return (
    <Box sx={columnSx} data-testid="restore-approve-memory">
      {pending === 0 ? null : (
        <Typography variant="bodySmall" sx={mutedSx}>
          {t('projectBackup.memory.pending', '{{count}} memory entries wait for approval. An agent does not read them before they are approved.', { count: pending })}
        </Typography>
      )}
      <AgentLines agents={agents} />
      <BaseBtn variant="secondary" onClick={() => approve.mutate(agents)} disabled={approve.isPending || agents.length === 0} data-testid="restore-approve-all">
        {t('projectBackup.memory.approveAll', 'Approve all')}
      </BaseBtn>
      <ApprovalAnswer approve={approve} none={restore.data !== undefined && agents.length === 0} />
    </Box>
  );
}

const columnSx = { display: 'flex', flexDirection: 'column', gap: 1, alignItems: 'flex-start' } as const;
const mutedSx = { color: 'role.textMuted' } as const;
const listSx = { margin: 0, paddingLeft: 3 } as const;
