import type { ReactNode } from 'react';

import { useNavigate } from '@tanstack/react-router';

import Box from '@mui/material/Box';

import type { SocialAuthorProfile } from '@/shared/api/generated/model';
import { useGetCurrentAuthor } from '@/shared/api/generated/social/social';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { EmptyState } from '@/shared/ui/empty-state';

import { useChatAddress } from '../model/useChatAddress';

/** The same fallback `useChatPageData` has while no project is selected. */
function usePersonalProject(): string | undefined {
  const author = (useGetCurrentAuthor().data as { readonly data?: SocialAuthorProfile } | undefined)?.data;
  return author?.personal_project_id || undefined;
}

function Notice({ testId, title, description, action }: { readonly testId: string; readonly title: string; readonly description: string; readonly action: ReactNode }): ReactNode {
  return (
    <Box role="alert" data-testid={testId} sx={{ display: 'flex', height: '100%', width: '100%', alignItems: 'center', justifyContent: 'center' }}>
      <EmptyState title={title} description={description} actions={action} />
    </Box>
  );
}

/**
 * Shows the chat page once its address is settled (`useChatAddress`): the
 * project it names is selected, and the chat is known by its GUID. Until then
 * it says what it waits for, or why the chat cannot be opened.
 */
export function ChatAddressGate({ children }: { readonly children: ReactNode }): ReactNode {
  const address = useChatAddress(usePersonalProject());
  const navigate = useNavigate();
  const newChat = (
    <BaseBtn variant="secondary" onClick={() => void navigate({ to: '/chat' })}>
      {t('chat.address.newChat', 'New chat')}
    </BaseBtn>
  );

  switch (address.kind) {
    case 'ready':
      return children;
    case 'pending':
      return <Box component="output" sx={{ display: 'block', p: 3 }}>{t('chat.address.opening', 'Opening the chat…')}</Box>;
    case 'noProject':
      return (
        <Notice
          testId="chat-address-no-project"
          title={t('chat.address.noProject.title', 'You do not have access to this project')}
          description={t('chat.address.noProject.text', 'This chat is in a project that you are not a member of, or that is suspended. Ask the person who sent you the link to add you to the project.')}
          action={newChat}
        />
      );
    case 'noChat':
      return (
        <Notice
          testId="chat-address-no-chat"
          title={t('chat.address.noChat.title', 'This chat is not available')}
          description={t('chat.address.noChat.text', 'It was deleted, it is in another project, or you do not have access to it.')}
          action={newChat}
        />
      );
    case 'failed':
      return (
        <Notice
          testId="chat-address-failed"
          title={t('chat.address.failed.title', 'The chat could not be opened')}
          description={t('chat.address.failed.text', 'Check your connection and try again.')}
          action={<BaseBtn variant="secondary" onClick={address.retry}>{t('chat.address.failed.retry', 'Try again')}</BaseBtn>}
        />
      );
  }
}
