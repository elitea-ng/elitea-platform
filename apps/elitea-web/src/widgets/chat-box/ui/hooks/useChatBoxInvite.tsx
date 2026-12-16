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
 *
 * Issue 3910: the first send shows its message before it creates the conversation, so "before the first message" is
 * already over when the conversation is announced. The people waiting are attached whenever the person may still
 * invite in the project they were picked in; the message gate only decides whether the picker is offered. Reopening
 * the picker shows everyone already invited (waiting, or already in the chat) as checked, and unchecking takes them
 * out again: the picker answers the whole invited set, not an addition.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import { useAddParticipantMutation, useDeleteParticipantMutation } from '@/entities/participant';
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

/** A person in the chat: the user participants of the conversation, as the picker's rows, with the participant row id. */
interface Member {
  readonly person: PickedUser;
  readonly rowId: string | undefined;
}

function field(row: Readonly<Record<string, unknown>>, snake: string, camel: string): unknown {
  return row[snake] ?? row[camel];
}

/** The conversation's people other than the signed-in one; rows arrive snake_case from the wire or camelCase once normalised. */
function chatMembers(participants: readonly unknown[] | undefined, selfId: string | undefined): Member[] {
  return (participants ?? []).flatMap((entry) => {
    if (typeof entry !== 'object' || entry === null) return [];
    const row = entry as Readonly<Record<string, unknown>>;
    if (field(row, 'entity_name', 'entityName') !== 'user') return [];
    const meta = (field(row, 'entity_meta', 'entityMeta') ?? {}) as Readonly<Record<string, unknown>>;
    const userId = meta['id'];
    if ((typeof userId !== 'string' && typeof userId !== 'number') || String(userId) === selfId) return [];
    // `ListParticipants` resolves the display name into the row's `meta.user_name`; an add echoes it in `entity_meta`.
    const rowMeta = (row['meta'] ?? {}) as Readonly<Record<string, unknown>>;
    const name = [field(rowMeta, 'user_name', 'userName'), field(meta, 'user_name', 'userName'), meta['name']].find((value) => typeof value === 'string' && value !== '');
    const rowId = row['id'];
    return [{ person: { id: userId, ...(typeof name === 'string' ? { name } : {}) }, rowId: typeof rowId === 'string' || typeof rowId === 'number' ? String(rowId) : undefined }];
  });
}

/** Team project (known and not the personal one) and the `users.view` grant, as the Participants panel reads them. */
function useInviteEligibility(projectId: string | number | undefined): { readonly eligible: boolean; readonly selfId: string | undefined } {
  const project = projectId === undefined ? undefined : String(projectId);
  const author = useGetCurrentAuthor().data?.data as SocialAuthorProfile | undefined;
  const permissions = usePermissionList(project ?? '', { query: { enabled: project !== undefined && project !== '' } });
  const granted = (permissions.data?.data as Permission[] | undefined)?.some((entry) => entry.enabled && entry.name === PERMISSIONS.users.view) === true;
  return { eligible: isTeamProject(project, author?.personal_project_id) && granted, selfId: idOf(author) };
}

function isTeamProject(project: string | undefined, personal: string | undefined): boolean {
  return project !== undefined && project !== '' && personal !== undefined && personal !== project;
}

function idOf(author: SocialAuthorProfile | undefined): string | undefined {
  return author?.id === undefined ? undefined : String(author.id);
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
    /** The whole invited set the picker ends with: people in it are invited, people left out of it are not. */
    readonly onAddUsers: (users: PickedUser[]) => void;
    /** Everyone already invited (waiting, or already in the chat): the picker shows them checked, and they can be unchecked. */
    readonly selected: readonly PickedUser[];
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
  /** The conversation's own participants: the people in it are shown to the picker as already invited. */
  readonly participants?: readonly unknown[] | undefined;
}): ChatBoxInvite {
  const { projectId, conversationId, hasMessages, isAgentsPage, editorTest, participants } = params;
  const enabled = !isAgentsPage && !editorTest;
  const { eligible, selfId } = useInviteEligibility(enabled ? projectId : undefined);
  const mayInvite = enabled && eligible;
  const offered = mayInvite && !hasMessages;
  const { mutateAsync: addParticipants } = useAddParticipantMutation();
  const { mutateAsync: deleteParticipant } = useDeleteParticipantMutation();
  const [isOpen, setIsOpen] = useState(false);
  const [waiting, setWaiting] = useState<readonly PickedUser[]>([]);
  // Added from here and not yet in the conversation's refetched participants.
  const [attached, setAttached] = useState<readonly PickedUser[]>([]);
  // The waiting people belong to the project they were picked in.
  const waitingRef = useRef<{ readonly projectId: string | number | undefined; readonly people: readonly PickedUser[] }>({ projectId, people: [] });
  // Issue 3910: whether the person may still invite, NOT whether the chat still has no message. The conversation is
  // announced after its first message is on screen, so a gate on "no message yet" dropped every waiting person.
  const mayInviteRef = useRef(mayInvite);
  mayInviteRef.current = mayInvite;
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
        () => setAttached((prior) => [...prior, ...users]),
        failed,
      );
    },
    [addParticipants, projectId],
  );

  const members = useMemo(() => chatMembers(participants, selfId), [participants, selfId]);
  // Everyone invited: waiting for the chat, already in it, or just added and not yet in the refetched participants.
  const invited = useMemo(() => {
    const seen = new Set<string>();
    return [...members.map((member) => member.person), ...attached, ...waiting].filter((person) => {
      const id = String(person['id']);
      if (seen.has(id)) return false;
      seen.add(id);
      return true;
    });
  }, [members, attached, waiting]);

  const detach = useCallback(
    (target: string | number, users: readonly PickedUser[]) => {
      if (projectId === undefined || users.length === 0) return;
      const failed = (who: readonly PickedUser[]) => setError(t('widgets.chatBox.inviteRemoveFailed', 'Could not remove {{names}} from this chat. Remove them from Participants.', { names: displayNames(who) }));
      const rows = new Map(members.flatMap((member) => (member.rowId === undefined ? [] : [[String(member.person['id']), member.rowId] as const])));
      const unknown = users.filter((user) => !rows.has(String(user['id'])));
      if (unknown.length > 0) failed(unknown);
      for (const user of users) {
        const rowId = rows.get(String(user['id']));
        if (rowId === undefined) continue;
        void deleteParticipant({ projectId, conversationId: String(target), id: rowId }).then(
          () => setAttached((prior) => prior.filter((person) => String(person['id']) !== String(user['id']))),
          () => failed([user]),
        );
      }
    },
    [deleteParticipant, members, projectId],
  );

  const onAddUsers = useCallback(
    (users: PickedUser[]) => {
      const people = invitable(users);
      if (conversationId === undefined) {
        setWaitingPeople(people);
        return;
      }
      const chosen = new Set(userIds(people).map(String));
      const already = new Set(userIds(invited).map(String));
      void attach(conversationId, people.filter((user) => !already.has(String(user['id']))));
      detach(conversationId, invited.filter((user) => !chosen.has(String(user['id']))));
    },
    [attach, conversationId, detach, invited, setWaitingPeople],
  );

  const wrapCreated = useCallback(
    <C extends CreatedConversation>(onCreated: (conversation: C) => void) =>
      (conversation: C) => {
        // Read before `onCreated`: it moves the screen to the new conversation, which clears the waiting list.
        const { projectId: pickedIn, people } = waitingRef.current;
        if (people.length > 0 && pickedIn === projectId && mayInviteRef.current) {
          setWaitingPeople([]);
          void attach(conversation.id, people);
        }
        onCreated(conversation);
      },
    [attach, projectId, setWaitingPeople],
  );

  const open = useCallback(() => setIsOpen(true), []);
  const close = useCallback(() => setIsOpen(false), []);
  const menu = useMemo(() => (offered ? { count: invited.length, onOpen: open } : undefined), [offered, invited.length, open]);

  const picker = { open: isOpen && menu !== undefined, onClose: close, onAddUsers, selected: invited, error, onDismissError: () => setError(undefined) };
  return { menu, wrapCreated, picker };
}
