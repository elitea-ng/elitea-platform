/** Names the toolkits of this chat that were deleted: agents answer without them (issue 4081). The server marks them (`meta.toolkit_deleted`). */
import type { ReactElement } from 'react';

import Typography from '@mui/material/Typography';

import type { Participant } from '@/entities/participant';
import { t } from '@/shared/i18n';

export function DeletedToolkitsNotice({ participants }: { readonly participants: readonly Participant[] | undefined }): ReactElement | null {
  const deleted = (participants ?? []).filter((participant) => participant.meta?.toolkitDeleted === true);
  if (deleted.length === 0) return null;
  const names = deleted.map((toolkit) => toolkit.meta?.name ?? toolkit.entityMeta?.name ?? t('widgets.chatBox.toolkitDeleted.unnamed', 'a toolkit without a name')).join(', ');
  return (
    <Typography component="output" data-testid="chat-toolkit-deleted-notice" variant="bodySmall" sx={{ display: 'block', px: 2, py: 1 }}>
      {t('widgets.chatBox.toolkitDeleted', 'Deleted from the project: {{names}}. Agents answer without the deleted toolkits. You can remove them in Participants.', { names })}
    </Typography>
  );
}
