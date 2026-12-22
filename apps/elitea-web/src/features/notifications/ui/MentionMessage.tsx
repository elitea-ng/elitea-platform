/**
 * The bell row of a `chat_user_mentioned` notification (issue 3705):
 * "<sender> mentioned you · Open chat". The whole line is one button (issue
 * 3934) that opens the conversation at the mentioning message through `/$projectId/$` (ROUTE-070), which selects the
 * mention's project first; the chat page reads `conversation` and
 * `message_id` from the search (`pages/chat`, `useDeepLinkedConversationId`).
 */
import type { MouseEvent, ReactElement } from 'react';

import { useNavigate } from '@tanstack/react-router';

import Box from '@mui/material/Box';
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

  const sentence = sender === undefined
    ? t('notifications.mention.anonymous', 'You were mentioned')
    : t('notifications.mention.bySender', '{{sender}} mentioned you', { sender });

  return (
    <Typography variant={textVariant} sx={{ color: textColor }} data-testid="mention-message">
      {target === null ? sentence : (
        // Issue 3934: the sentence is part of the button, so a click on the person's name opens the chat too.
        <Link
          component="button"
          underline="none"
          variant={textVariant}
          sx={{ cursor: 'pointer', color: textColor, textAlign: 'start', verticalAlign: 'baseline' }}
          onClick={open}
        >
          {sentence}
          {' · '}
          <Box component="span" sx={{ textDecoration: 'underline', color: linkColor }}>
            {t('notifications.mention.openChat', 'Open chat')}
          </Box>
        </Link>
      )}
    </Typography>
  );
}
