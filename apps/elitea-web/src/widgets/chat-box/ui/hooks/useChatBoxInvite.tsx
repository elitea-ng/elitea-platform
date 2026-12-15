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

/** Only a person with a usable id can be invited: the picker's other rows are never queued, so they never inflate the count. */
function invitable(users: readonly PickedUser[]): PickedUser[] {
  return users.filter((user) => userIds([user]).length === 1);
}

function displayNames(users: readonly PickedUser[]): string {
  return users.map((user) => (typeof user['name'] === 'string' && user['name'] !== '' ? user['name'] : String(user['id']))).join(', ');
}

/** The picker excludes by the wire shape of a participant row. */
function asUserRows(ids: readonly (string | number)[]): { entity_name: string; entity_meta: { id: string | number } }[] {
  return ids.map((id) => ({ entity_name: 'user', entity_meta: { id } }));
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
  /** The conversation's own participants: people already in it are not offered again. */
  readonly participants?: readonly unknown[] | undefined;
}): ChatBoxInvite {
  const { projectId, conversationId, hasMessages, isAgentsPage, editorTest, participants } = params;
  const enabled = !isAgentsPage && !editorTest;
  const eligible = useInviteEligibility(enabled ? projectId : undefined);
  const offered = enabled && eligible && !hasMessages;
  const { mutateAsync: addParticipants } = useAddParticipantMutation();
  const [isOpen, setIsOpen] = useState(false);
  const [waiting, setWaiting] = useState<readonly PickedUser[]>([]);
  const [attached, setAttached] = useState<readonly (string | number)[]>([]);
  // The waiting people belong to the project they were picked in.
  const waitingRef = useRef<{ readonly projectId: string | number | undefined; readonly people: readonly PickedUser[] }>({ projectId, people: [] });
  const offeredRef = useRef(offered);
  offeredRef.current = offered;
  const [error, setError] = useState<string | undefined>(undefined);

  const setWaitingPeople = useCallback((people: readonly PickedUser[]) => {
    waitingRef.current = { projectId, people };
    setWaiting(people);
  }, [projectId]);

  // Another conversation or another project is on screen: people picked for the draft do not follow the person there.
  useEffect(() => {
    waitingRef.current = { projectId, people: [] };
    setWaiting([]);
    setAttached([]);
  }, [conversationId, projectId]);

  // A picker left open must not reopen by itself when the invite is offered again.
  useEffect(() => {
    if (!offered) setIsOpen(false);
  }, [offered]);

  const attach = useCallback(
    (target: string | number | undefined, users: readonly PickedUser[]) => {
      const failed = () => setError(t('widgets.chatBox.inviteFailed', 'Could not add {{names}} to this chat. Add them from Participants.', { names: displayNames(users) }));
      const ids = userIds(users);
      if (projectId === undefined || ids.length === 0) return Promise.resolve();
      if (target === undefined) {
        failed();
        return Promise.resolve();
      }
      return addParticipants({ projectId, conversationId: String(target), participants: ids.map(toUserParticipant) }).then(
        () => setAttached((prior) => [...prior, ...ids]),
        failed,
      );
    },
    [addParticipants, projectId],
  );

  const onAddUsers = useCallback(
    (users: PickedUser[]) => {
      const people = invitable(users);
      if (conversationId !== undefined) {
        void attach(conversationId, people);
        return;
      }
      const known = new Set(userIds(waitingRef.current.people).map(String));
      setWaitingPeople([...waitingRef.current.people, ...people.filter((user) => !known.has(String(user['id'])))]);
    },
    [attach, conversationId, setWaitingPeople],
  );

  const wrapCreated = useCallback(
    <C extends CreatedConversation>(onCreated: (conversation: C) => void) =>
      (conversation: C) => {
        const { projectId: pickedIn, people } = waitingRef.current;
        if (people.length > 0 && pickedIn === projectId && offeredRef.current) {
          setWaitingPeople([]);
          void attach(conversation.id, people);
        }
        onCreated(conversation);
      },
    [attach, projectId, setWaitingPeople],
  );

  const open = useCallback(() => setIsOpen(true), []);
  const close = useCallback(() => setIsOpen(false), []);
  const menu = useMemo(() => (offered ? { count: waiting.length, onOpen: open } : undefined), [offered, waiting.length, open]);
  // Everyone already in the chat, waiting to join it or just added is shown to the picker as invited, so it never offers them twice.
  const invited = useMemo(() => [...(participants ?? []), ...asUserRows([...userIds(waiting), ...attached])], [participants, waiting, attached]);

  const picker = { open: isOpen && menu !== undefined, onClose: close, onAddUsers, participants: invited as readonly Readonly<Record<string, unknown>>[], error, onDismissError: () => setError(undefined) };
  return { menu, wrapCreated, picker };
}
