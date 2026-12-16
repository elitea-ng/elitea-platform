/** The "Invite Users" picker and its failure toast (issue 3708); the state is `useChatBoxInvite`'s. */
import type { ReactNode } from 'react';

import { AddNewUserModal } from '@/features/chat-participants';
import { ErrorToast } from '@/shared/ui/ErrorToast';

import type { ChatBoxInvite } from './hooks/useChatBoxInvite';

export function ChatBoxInvitePicker({ invite }: { readonly invite: ChatBoxInvite }): ReactNode {
  const { open, onClose, onAddUsers, selected, participants, error, onDismissError } = invite.picker;
  return (
    <>
      {/* Mounted only while open: each opening starts from the people invited so far (issue 3910). */}
      {open && <AddNewUserModal open onClose={onClose} onAddUsers={onAddUsers} initialSelected={selected} participants={participants} />}
      <ErrorToast message={error} onClose={onDismissError} testId="chat-invite-error-toast" />
    </>
  );
}
