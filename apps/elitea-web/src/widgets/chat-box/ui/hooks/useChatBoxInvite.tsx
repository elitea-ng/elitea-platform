/**
 * "Invite Users" in the composer's "+" menu (issue 3708).
 *
 * The old UI let a person add colleagues to a new chat in a team project from the "+" menu until the first message.
 * Here a participant is a row against a conversation id, and a new chat has none until its first send (or a "+" pick)
 * creates one. So the people picked before that wait in this hook, and are attached, through the same add-participant
 * call the Participants panel makes, the moment the conversation is created. A chat that already exists but has no
 * message yet (an eagerly created one) takes the pick straight away.
 *
 * Offered only in a team project (the selected project is not the person's personal one), before the first message,
 * and to a person who may list users: the Participants panel's own "add" has the same gate. A failed attach is said in
 * a toast; the chat itself is not affected.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import { useAddParticipantMutation } from '@/entities/participant';
import { usePermissionList } from '@/shared/api/generated/auth/auth';
import type { Permission, SocialAuthorProfile } from '@/shared/api/generated/model';
import { useGetCurrentAuthor } from '@/shared/api/generated/social/social';
import { t } from '@/shared/i18n';
import { PERMISSIONS } from '@/shared/lib/permissions';
import type { PlusChatButtonInvite } from '@/widgets/chat';

type PickedUser = Readonly<Record<string, unknown>>;
type CreatedConversation = { readonly id?: string | number; readonly uuid?: string };

/** One participant row, the id ALONE: the server resolves the display name, a name sent from here would show on everyone's screen. */
function toUserParticipant(id: string | number): { entity_name: string; entity_meta: Record<string, unknown>; entity_settings: Record<string, unknown> } {
  return { entity_name: 'user', entity_meta: { id: String(id) }, entity_settings: {} };
}

function userIds(users: readonly PickedUser[]): (string | number)[] {
  return users.map((user) => user['id']).filter((id): id is string | number => typeof id === 'string' || typeof id === 'number');
}

/** Team project (known and not the personal one) and the `users.view` grant, as the Participants panel reads them. */
function useInviteEligibility(projectId: string | number | undefined): boolean {
  const project = projectId === undefined ? undefined : String(projectId);
  const author = useGetCurrentAuthor().data?.data as SocialAuthorProfile | undefined;
  const permissions = usePermissionList(project ?? '', { query: { enabled: project !== undefined && project !== '' } });
  const granted = (permissions.data?.data as Permission[] | undefined)?.some((entry) => entry.enabled && entry.name === PERMISSIONS.users.view) === true;
  const personal = author?.personal_project_id;
  return project !== undefined && project !== '' && personal !== undefined && personal !== project && granted;
}

export interface ChatBoxInvite {
  /** The "+" menu's row; `undefined` when the chat cannot take an invite. */
  readonly menu: PlusChatButtonInvite | undefined;
  /** Wraps the chat's created-conversation callback: attaches the people waiting to the new conversation first. */
  readonly wrapCreated: <C extends CreatedConversation>(onCreated: (conversation: C) => void) => (conversation: C) => void;
  /** What `ChatBoxInvitePicker` shows: the picker and the failure toast. */
  readonly picker: {
    readonly open: boolean;
    readonly onClose: () => void;
    readonly onAddUsers: (users: PickedUser[]) => void;
    /** The people already waiting, in the shape the picker excludes by. */
    readonly participants: readonly Readonly<Record<string, unknown>>[];
    readonly error: string | undefined;
    readonly onDismissError: () => void;
  };
}

export function useChatBoxInvite(params: {
  readonly projectId: string | number | undefined;
  readonly conversationId: string | number | undefined;
  readonly hasMessages: boolean;
  /** The agents page and the editor test pane have no invite. */
  readonly isAgentsPage: boolean | undefined;
  readonly editorTest: unknown;
}): ChatBoxInvite {
  const { projectId, conversationId, hasMessages, isAgentsPage, editorTest } = params;
  const enabled = !isAgentsPage && !editorTest;
  const eligible = useInviteEligibility(enabled ? projectId : undefined);
  const { mutateAsync: addParticipants } = useAddParticipantMutation();
  const [isOpen, setIsOpen] = useState(false);
  const [waiting, setWaiting] = useState<readonly PickedUser[]>([]);
  const waitingRef = useRef<readonly PickedUser[]>([]);
  const [error, setError] = useState<string | undefined>(undefined);

  const setWaitingPeople = useCallback((people: readonly PickedUser[]) => {
    waitingRef.current = people;
    setWaiting(people);
  }, []);

  // Another conversation is on screen: people picked for the draft do not follow the person there.
  useEffect(() => {
    setWaitingPeople([]);
  }, [conversationId, setWaitingPeople]);

  const attach = useCallback(
    (target: string | number, users: readonly PickedUser[]) => {
      const ids = userIds(users);
      if (projectId === undefined || ids.length === 0) return Promise.resolve();
      return addParticipants({ projectId, conversationId: String(target), participants: ids.map(toUserParticipant) }).then(
        () => undefined,
        () => setError(t('widgets.chatBox.inviteFailed', 'The people could not be added to this chat. Add them from Participants.')),
      );
    },
    [addParticipants, projectId],
  );

  const onAddUsers = useCallback(
    (users: PickedUser[]) => {
      if (conversationId !== undefined) {
        void attach(conversationId, users);
        return;
      }
      const known = new Set(userIds(waitingRef.current).map(String));
      setWaitingPeople([...waitingRef.current, ...users.filter((user) => !known.has(String(user['id'])))]);
    },
    [attach, conversationId, setWaitingPeople],
  );

  const wrapCreated = useCallback(
    <C extends CreatedConversation>(onCreated: (conversation: C) => void) =>
      (conversation: C) => {
        const people = waitingRef.current;
        if (people.length > 0 && conversation.id !== undefined) {
          setWaitingPeople([]);
          void attach(conversation.id, people);
        }
        onCreated(conversation);
      },
    [attach, setWaitingPeople],
  );

  const open = useCallback(() => setIsOpen(true), []);
  const close = useCallback(() => setIsOpen(false), []);
  const menu = useMemo(
    () => (enabled && eligible && !hasMessages ? { count: waiting.length, onOpen: open } : undefined),
    [enabled, eligible, hasMessages, waiting.length, open],
  );
  // People waiting are shown to the picker as already invited, so it never offers them twice.
  const waitingRows = useMemo(() => waiting.map((user) => ({ entity_name: 'user', entity_meta: { id: user['id'] } })), [waiting]);

  const picker = { open: isOpen && menu !== undefined, onClose: close, onAddUsers, participants: waitingRows, error, onDismissError: () => setError(undefined) };
  return { menu, wrapCreated, picker };
}
