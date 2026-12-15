/**
 * The bell row of a `chat_user_mentioned` notification (issue 3705):
 * "<sender> mentioned you · Open chat". The link opens the conversation at the
 * mentioning message through `/$projectId/$` (ROUTE-070), which selects the
 * mention's project first; the chat page reads `conversation` and
 * `message_id` from the search (`pages/chat`, `useDeepLinkedConversationId`).
 */
import type { MouseEvent, ReactElement } from 'react';

import { useNavigate } from '@tanstack/react-router';

import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';
import type { TypographyProps } from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { FullNotificationMeta } from '../api/normalize';
import { mentionSender, mentionTarget } from '../lib/mention';

export interface MentionMessageProps {
  readonly meta: FullNotificationMeta | undefined;
  readonly projectId: string | undefined;
  readonly textVariant: TypographyProps['variant'];
  readonly textColor: string;
  readonly linkColor: string;
  readonly onCloseNotificationList?: (() => void) | undefined;
}

export function MentionMessage(props: MentionMessageProps): ReactElement {
  const { meta, projectId, textVariant, textColor, linkColor, onCloseNotificationList } = props;
  const navigate = useNavigate();
  const sender = mentionSender(meta);
  const target = mentionTarget(meta, projectId);

  const open = (event: MouseEvent): void => {
    event.preventDefault();
    onCloseNotificationList?.();
    if (target === null) return;
    void navigate({
      to: '/$projectId/$',
      params: { projectId: target.projectId, _splat: 'chat' },
      search: { conversation: target.conversationId, ...(target.messageId === undefined ? {} : { message_id: target.messageId }) },
    });
  };

  return (
    <Typography variant={textVariant} sx={{ color: textColor }} data-testid="mention-message">
      {sender === undefined
        ? t('notifications.mention.anonymous', 'You were mentioned')
        : t('notifications.mention.bySender', '{{sender}} mentioned you', { sender })}
      {target !== null && (
        <>
          {' · '}
          <Link
            component="button"
            variant={textVariant}
            sx={{ textDecoration: 'underline', cursor: 'pointer', color: linkColor, verticalAlign: 'baseline' }}
            onClick={open}
          >
            {t('notifications.mention.openChat', 'Open chat')}
          </Link>
        </>
      )}
    </Typography>
  );
}
