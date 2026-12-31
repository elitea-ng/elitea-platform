/**
 * The note under an answer that was asked for in the run's last permitted step (#4929): the agent used all its
 * steps, so the answer may be incomplete. A person who may edit the agent also learns where the limit is set.
 * Quiet, in the style of the step-limit and skipped-capabilities notes.
 */
import { useMemo } from 'react';

import Alert from '@mui/material/Alert';
import Typography from '@mui/material/Typography';

import { usePermissionList } from '@/shared/api/generated/auth/auth';
import type { Permission } from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';

/** The permission that lets a person change an agent's settings. */
const EDIT_AGENT_PERMISSION = 'models.applications.application.update';

function useCanEditAgent(projectId: string | undefined): boolean {
  const query = usePermissionList(projectId ?? '', { query: { enabled: projectId !== undefined && projectId !== '' } });
  return useMemo(() => {
    const list = unwrapBody(query.data) as Permission[] | undefined;
    return Array.isArray(list) && list.some((entry) => entry.enabled && entry.name === EDIT_AGENT_PERMISSION);
  }, [query.data]);
}

export function StepLimitAnsweredNotice({ projectId }: { readonly projectId: string | undefined }) {
  const canEdit = useCanEditAgent(projectId);
  return (
    <Alert severity="info" data-testid="chat-message-step-limit-answered" sx={{ alignSelf: 'stretch', width: '100%' }}>
      <Typography variant="bodySmall" component="p">
        {t('features.chatMessages.stepLimitAnswered', 'This agent used all its steps, so the answer may be incomplete.')}
      </Typography>
      {canEdit && (
        <Typography variant="bodySmall" component="p" data-testid="chat-message-step-limit-answered-edit">
          {t('features.chatMessages.stepLimitAnsweredEdit', "You can raise the step limit under Advanced in the agent's settings.")}
        </Typography>
      )}
    </Alert>
  );
}
