/**
 * One line under the chat while the project agreed that answers may be scored
 * from chat history (ADR-0040 Amendment 1, owner question O1). Everyone who
 * can read the project's chats sees it, a viewer too.
 */
import type { ReactNode } from 'react';

import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { useMonitoringNotice } from '../model/useAgentMonitoring';

export function MonitoringChatNotice({ projectId }: { readonly projectId: string | undefined }): ReactNode {
  const notice = useMonitoringNotice(projectId);
  if (notice.data?.chat_history_scored !== true) return null;
  return (
    <Typography component="p" variant="bodySmall" color="role.text" align="center" sx={{ px: 2, pb: 1 }} data-testid="chat-monitoring-notice">
      {t('features.agentMonitoring.chatNotice', 'This project may score agent answers from chat history. Contact and payment data is masked first, names are not.')}
    </Typography>
  );
}
