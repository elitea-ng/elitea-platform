/**
 * Reads the address of the chat page and keeps it in its full form,
 * `/{project}/chat/{guid}` (issue 4458).
 *
 * - The address names another project than the selected one: that project is
 *   selected, with no reload. When the person is not a member, the page says so.
 * - The person selects another project while a chat is open: the address would
 *   put the old project straight back, so a new chat of the new project opens.
 * - The address names the chat by its number, or names no project: it is
 *   replaced once the chat is loaded, without a history entry and with its
 *   query and hash.
 *
 * A chat is shown and cached under its GUID only. One that was read by its
 * number hands its row over to the GUID's entry first, so nothing is read or
 * kept twice.
 */
import { useEffect, useRef, useState } from 'react';

import { useNavigate, useParams } from '@tanstack/react-router';
import { useQueryClient } from '@tanstack/react-query';

import { conversationApi } from '@/entities/conversation';
import { chatRoute, isWholeNumberId } from '@/shared/lib/chatAddress';
import { usePublicProjectId } from '@/shared/lib/hooks/usePublicProjectId';
import { readPersistedProject } from '@/shared/lib/selectedProjectPersistence';
import { useSelectedProject } from '@/widgets/app-shell';
import { useProjectOptions } from '@/widgets/sidebar';

export type ChatAddressState =
  | { readonly kind: 'ready' }
  | { readonly kind: 'pending' }
  /** The project is not one of the caller's, or it is suspended. */
  | { readonly kind: 'noProject' }
  /** The project has no such chat for this caller. */
  | { readonly kind: 'noChat' }
  | { readonly kind: 'failed'; readonly retry: () => void };

const READY: ChatAddressState = { kind: 'ready' };
const PENDING: ChatAddressState = { kind: 'pending' };

interface AddressedProject {
  readonly state: ChatAddressState;
  /** The project the page works in; undefined before one is selected. */
  readonly projectId: string | undefined;
}

function useAddressedProject(addressed: string | undefined, personalProjectId: string | undefined): AddressedProject {
  const { project, selectProject } = useSelectedProject();
  const { projects, isLoading, isError, refetch } = useProjectOptions(usePublicProjectId());
  const navigate = useNavigate();
  /** The project of this address, once it was the selected one. */
  const applied = useRef<string | undefined>(undefined);
  /** The project the list was read again for: it may have been joined since the list was cached. */
  const [asked, setAsked] = useState<string>();

  const selectedId = project?.id;
  const listed = projects.find((candidate) => String(candidate.id) === addressed && !candidate.suspended);
  const isMissing = addressed !== undefined && selectedId !== addressed && !isLoading && !isError && listed === undefined;

  useEffect(() => {
    if (addressed === undefined) {
      applied.current = undefined;
      return;
    }
    if (selectedId === addressed) {
      applied.current = addressed;
      return;
    }
    if (applied.current === addressed) {
      applied.current = undefined;
      void navigate({ to: '/chat', ignoreBlocker: true });
      return;
    }
    if (listed !== undefined) selectProject(String(listed.id), listed.name);
  }, [addressed, selectedId, listed, selectProject, navigate]);

  useEffect(() => {
    if (!isMissing || asked === addressed) return;
    void refetch().finally(() => setAsked(addressed));
  }, [isMissing, asked, addressed, refetch]);

  const state = projectState({
    isApplied: addressed === undefined || selectedId === addressed || (addressed === personalProjectId && isNothingSelected(project)),
    isError,
    isMissing,
    isReadAgain: asked === addressed,
    retry: () => void refetch(),
  });
  return { state, projectId: state.kind === 'ready' ? (addressed ?? selectedId ?? personalProjectId) : undefined };
}

/** The page falls back to the personal project while nothing is selected, or stored to be selected. */
function isNothingSelected(project: unknown): boolean {
  return project === null && readPersistedProject() === null;
}

function projectState(project: { readonly isApplied: boolean; readonly isError: boolean; readonly isMissing: boolean; readonly isReadAgain: boolean; readonly retry: () => void }): ChatAddressState {
  if (project.isApplied) return READY;
  if (project.isError) return { kind: 'failed', retry: project.retry };
  return project.isMissing && project.isReadAgain ? { kind: 'noProject' } : PENDING;
}

function isRefusal(error: unknown): boolean {
  const failure = (error as { readonly failure?: { readonly kind?: unknown; readonly status?: unknown } } | null)?.failure;
  return failure?.kind === 'http' && (failure.status === 404 || failure.status === 403);
}

interface ChatParams {
  readonly projectId?: string;
  readonly conversationId?: string;
}

export function useChatAddress(personalProjectId: string | undefined): ChatAddressState {
  const { projectId: addressedProject, conversationId } = useParams({ strict: false }) as ChatParams;
  const { state, projectId } = useAddressedProject(addressedProject, personalProjectId);
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const isEnabled = state.kind === 'ready' && projectId !== undefined && conversationId !== undefined;
  const details = conversationApi.useDetails({ projectId: projectId ?? '', id: conversationId ?? '' }, { enabled: isEnabled });
  const row = isEnabled ? details.data : undefined;
  // A row without a GUID stays under the number it was read by.
  const guid = row === undefined ? undefined : (row.uuid ?? conversationId);
  const isFullForm = guid === conversationId && addressedProject !== undefined;

  useEffect(() => {
    if (guid === undefined || projectId === undefined || isFullForm) return;
    if (guid !== conversationId) queryClient.setQueryData(conversationApi.detailsKey({ projectId, id: guid }), row);
    void navigate({
      ...chatRoute(projectId, guid),
      search: true,
      hash: true,
      replace: true,
      ignoreBlocker: true,
      resetScroll: false,
    });
  }, [row, guid, conversationId, projectId, isFullForm, navigate, queryClient]);

  const previous = useRef<{ readonly projectId: string; readonly id: string } | undefined>(undefined);
  useEffect(() => {
    const last = previous.current;
    previous.current = projectId === undefined || conversationId === undefined ? undefined : { projectId, id: conversationId };
    if (last === undefined || last.id === conversationId || !isWholeNumberId(last.id)) return;
    queryClient.removeQueries({ queryKey: conversationApi.detailsKey({ projectId: last.projectId, id: last.id }), exact: true });
  }, [projectId, conversationId, queryClient]);

  if (state.kind !== 'ready' || !isEnabled) return state;
  return chatState({ conversationId, guid, error: details.isError ? details.error : undefined, retry: () => void details.refetch() });
}

function chatState(chat: { readonly conversationId: string; readonly guid: string | undefined; readonly error: unknown; readonly retry: () => void }): ChatAddressState {
  if (chat.guid !== undefined) return chat.guid === chat.conversationId ? READY : PENDING;
  if (isRefusal(chat.error)) return { kind: 'noChat' };
  // A GUID is the final address: the page loads it, and shows its own error.
  if (!isWholeNumberId(chat.conversationId)) return READY;
  return chat.error === undefined ? PENDING : { kind: 'failed', retry: chat.retry };
}
