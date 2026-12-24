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
 * the picker shows the people invited from it (waiting, or added to this chat) as checked, and unchecking takes them
 * out again: the picker answers the whole invited set, not an addition. People who joined the chat another way are
 * not offered and are not removable here; that is the Participants panel's job.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import { useAddParticipantMutation, useDeleteParticipantMutation } from '@/entities/participant';
import { usePermissionList } from '@/shared/api/generated/auth/auth';
import type { Permission, SocialAuthorProfile } from '@/shared/api/generated/model';
import { useGetCurrentAuthor } from '@/shared/api/generated/social/social';
import { t } from '@/shared/i18n';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { personName } from '@/shared/lib/personName';
import type { PlusChatButtonInvite } from '@/widgets/chat';
import type { ChatId, ProjectId } from '@elitea/client-core/ids';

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
  return users.map((user) => personName(user) ?? String(user['id'])).join(', ');
}

/** The picker excludes by the wire shape of a participant row. */
function asUserRows(ids: readonly (string | number)[]): { entity_name: string; entity_meta: { id: string | number } }[] {
  return ids.map((id) => ({ entity_name: 'user', entity_meta: { id } }));
}

function sameId(left: PickedUser, right: PickedUser): boolean {
  return String(left['id']) === String(right['id']);
}

/** The add's answer, as `entities/participant` normalises it: the participant row id and the user id it holds. */
interface AddedRow {
  readonly id?: string | number;
  readonly entityMeta?: { readonly id?: unknown } | undefined;
}

/**
 * The people an add landed, with the participant row id it answered, so unchecking can remove them at once. After a
 * whole success everyone landed (a row the answer does not name only lacks its id); after a partial one, only those
 * the committed batches answered.
 */
function addedMembers(users: readonly PickedUser[], rows: readonly AddedRow[], all: boolean): Member[] {
  return users.flatMap((person) => {
    const row = rows.find((entry) => {
      const id = entry.entityMeta?.id;
      return (typeof id === 'string' || typeof id === 'number') && String(id) === String(person['id']);
    });
    if (row === undefined) return all ? [{ person, rowId: undefined }] : [];
    return [{ person, rowId: row.id === undefined ? undefined : String(row.id) }];
  });
}

/** The rows a batched add committed before a later batch failed (`addParticipantIntoConversation`). */
function addedBefore(reason: unknown): readonly AddedRow[] {
  const added = typeof reason === 'object' && reason !== null ? (reason as { readonly added?: unknown }).added : undefined;
  return Array.isArray(added) ? (added as AddedRow[]) : [];
}

function failureMessage(notAdded: readonly PickedUser[], notRemoved: readonly PickedUser[]): string | undefined {
  const parts = [
    notAdded.length > 0 ? t('widgets.chatBox.inviteFailed', 'Could not add {{names}} to this chat. Add them from Participants.', { names: displayNames(notAdded) }) : undefined,
    notRemoved.length > 0 ? t('widgets.chatBox.inviteRemoveFailed', 'Could not remove {{names}} from this chat. Remove them from Participants.', { names: displayNames(notRemoved) }) : undefined,
  ].filter((part): part is string => part !== undefined);
  return parts.length > 0 ? parts.join(' ') : undefined;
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
function useInviteEligibility(projectId: ProjectId | undefined): { readonly eligible: boolean; readonly selfId: string | undefined } {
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
  /** The people who join with the first message. */
  readonly waiting: readonly PickedUser[];
  /** What `ChatBoxInvitePicker` shows: the picker and the failure toast. */
  readonly picker: {
    readonly open: boolean;
    readonly onClose: () => void;
    /** The whole invited set the picker ends with: people in it are invited, people left out of it are not. */
    readonly onAddUsers: (users: PickedUser[]) => void;
    /** The people invited from here (waiting, or added to this chat): the picker shows them checked, and they can be unchecked. */
    readonly selected: readonly PickedUser[];
    /** The chat's other people, in the shape the picker excludes by: they are neither offered nor removable here. */
    readonly participants: readonly Readonly<Record<string, unknown>>[];
    readonly error: string | undefined;
    readonly onDismissError: () => void;
  };
}

export function useChatBoxInvite(params: {
  readonly projectId: ProjectId | undefined;
  readonly conversationId: ChatId | undefined;
  readonly hasMessages: boolean;
  /** The agents page and the editor test pane have no invite. */
  readonly isAgentsPage: boolean | undefined;
  readonly editorTest: unknown;
  /** The conversation's own participants: people already in it are not offered again. */
  readonly participants?: readonly unknown[] | undefined;
  /** Told the people who wait for the conversation, on every change (issue 4094). */
  readonly onWaiting?: ((people: readonly PickedUser[]) => void) | undefined;
}): ChatBoxInvite {
  const { projectId, conversationId, hasMessages, isAgentsPage, editorTest, participants, onWaiting } = params;
  const enabled = !isAgentsPage && !editorTest;
  const { eligible, selfId } = useInviteEligibility(enabled ? projectId : undefined);
  const mayInvite = enabled && eligible;
  const offered = mayInvite && !hasMessages;
  const { mutateAsync: addParticipants } = useAddParticipantMutation();
  const { mutateAsync: deleteParticipant } = useDeleteParticipantMutation();
  const [isOpen, setIsOpen] = useState(false);
  const [waiting, setWaiting] = useState<readonly PickedUser[]>([]);
  // The people this picker added to the conversation on screen, with their participant rows.
  const [attached, setAttached] = useState<readonly Member[]>([]);
  // The waiting people belong to the project they were picked in.
  const waitingRef = useRef<{ readonly projectId: ProjectId | undefined; readonly people: readonly PickedUser[] }>({ projectId, people: [] });
  // The conversation this picker just created: moving onto it keeps the people added to it.
  const createdRef = useRef<string | undefined>(undefined);
  // Issue 3910: whether the person may still invite, NOT whether the chat still has no message. The conversation is
  // announced after its first message is on screen, so a gate on "no message yet" dropped every waiting person.
  const mayInviteRef = useRef(mayInvite);
  mayInviteRef.current = mayInvite;
  const [error, setError] = useState<string | undefined>(undefined);

  useEffect(() => { onWaiting?.(waiting); }, [onWaiting, waiting]);

  const setWaitingPeople = useCallback((people: readonly PickedUser[]) => {
    waitingRef.current = { projectId, people };
    setWaiting(people);
  }, [projectId]);

  // Another conversation or another project is on screen: people picked for the draft do not follow the person there.
  useEffect(() => {
    waitingRef.current = { projectId, people: [] };
    setWaiting([]);
    if (conversationId === undefined || String(conversationId) !== createdRef.current) setAttached([]);
    createdRef.current = undefined;
  }, [conversationId, projectId]);

  // A picker left open must not reopen by itself when the invite is offered again.
  useEffect(() => {
    if (!offered) setIsOpen(false);
  }, [offered]);

  /** Adds the people and answers the ones that were NOT added (a later batch can fail after earlier ones landed). */
  const attach = useCallback(
    (target: string | number | undefined, users: readonly PickedUser[]): Promise<readonly PickedUser[]> => {
      if (projectId === undefined || userIds(users).length === 0) return Promise.resolve([]);
      if (target === undefined) return Promise.resolve(users);
      const record = (added: readonly Member[]) => {
        setAttached((prior) => [...prior.filter((member) => !added.some((row) => sameId(row.person, member.person))), ...added]);
        return users.filter((user) => !added.some((row) => sameId(row.person, user)));
      };
      return addParticipants({ projectId, conversationId: String(target), participants: userIds(users).map(toUserParticipant) }).then(
        (rows) => record(addedMembers(users, rows, true)),
        (reason: unknown) => record(addedMembers(users, addedBefore(reason), false)),
      );
    },
    [addParticipants, projectId],
  );

  const members = useMemo(() => chatMembers(participants, selfId), [participants, selfId]);
  // Issue 3910: the people invited from here, waiting for the chat or added to it. Only they are shown checked and can
  // be unchecked; people who joined the chat another way are not this picker's to remove.
  const invited = useMemo(() => [...attached.map((member) => member.person), ...waiting], [attached, waiting]);
  const excluded = useMemo(
    () => asUserRows(userIds(members.map((member) => member.person).filter((person) => !invited.some((user) => sameId(user, person))))),
    [members, invited],
  );

  /** Removes the people and answers the ones that could not be removed. */
  const detach = useCallback(
    (target: string | number, users: readonly PickedUser[]): Promise<readonly PickedUser[]> => {
      if (projectId === undefined || users.length === 0) return Promise.resolve([]);
      const rowOf = (user: PickedUser) => attached.find((member) => sameId(member.person, user))?.rowId ?? members.find((member) => sameId(member.person, user))?.rowId;
      return Promise.all(
        users.map((user) => {
          const rowId = rowOf(user);
          if (rowId === undefined) return Promise.resolve([user]);
          return deleteParticipant({ projectId, conversationId: String(target), id: rowId }).then(
            () => {
              setAttached((prior) => prior.filter((member) => !sameId(member.person, user)));
              return [];
            },
            () => [user],
          );
        }),
      ).then((failed) => failed.flat());
    },
    [attached, deleteParticipant, members, projectId],
  );

  const onAddUsers = useCallback(
    (users: PickedUser[]) => {
      const people = invitable(users);
      if (conversationId === undefined) {
        setWaitingPeople(people);
        return;
      }
      const adding = people.filter((user) => !invited.some((person) => sameId(person, user)));
      const removing = invited.filter((person) => !people.some((user) => sameId(person, user)));
      // One message for both halves of a save: a second failure must not hide the first.
      void Promise.all([attach(conversationId, adding), detach(conversationId, removing)]).then(([notAdded, notRemoved]) => setError(failureMessage(notAdded, notRemoved)));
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
          if (conversation.id !== undefined) createdRef.current = String(conversation.id);
          void attach(conversation.id, people).then((notAdded) => setError(failureMessage(notAdded, [])));
        }
        onCreated(conversation);
      },
    [attach, projectId, setWaitingPeople],
  );

  const open = useCallback(() => setIsOpen(true), []);
  const close = useCallback(() => setIsOpen(false), []);
  const menu = useMemo(() => (offered ? { count: invited.length, onOpen: open } : undefined), [offered, invited.length, open]);

  const picker = { open: isOpen && menu !== undefined, onClose: close, onAddUsers, selected: invited, participants: excluded, error, onDismissError: () => setError(undefined) };
  return { menu, wrapCreated, waiting, picker };
}
