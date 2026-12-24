/**
 * Split out of `ChatBox.tsx` to stay under the file-length/component-props
 * budgets (§3.5) — real internal-tools-config persistence.
 * `processes/chat/model/useInternalToolsConfig.ts` cannot be imported here
 * — `widgets/` may not import `processes/` (`no-upward-from-widgets`,
 * `.dependency-cruiser.cjs`) — so its small optimistic-update-then-PUT
 * logic is reproduced locally against the same `conversationApi.useEdit()`
 * mutation it itself uses, rather than duplicating a whole new endpoint.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import { useQueryClient } from '@tanstack/react-query';

import { fetchDefaultModules, seedableDefaultModules, useDefaultModules } from '@/shared/api/defaultModules';
import { normalizeInternalToolNames, useRuntimeCapabilities } from '@/shared/api/runtimeCapabilities';
import { conversationApi } from '@/entities/conversation';
import { agentEditorHooks } from '@/features/agents';
import type { ChatId, ProjectId } from '@elitea/client-core/ids';

export interface UseChatBoxInternalToolsParams {
  readonly conversationId: ChatId | undefined;
  readonly conversationMeta: Readonly<Record<string, unknown>> | undefined;
  readonly projectId: ProjectId | undefined;
  readonly isAgentsPage: boolean | undefined;
}

interface InternalToolsButtonTool {
  readonly key: string;
  readonly label: string;
  readonly enabled: boolean;
  readonly available: boolean;
  readonly unavailableReason?: string;
}

export interface UseChatBoxInternalToolsResult {
  /** `available: false` with its reason: a tool this deployment cannot run, shown off and disabled (issue 3362). */
  readonly internalToolsButtonTools: readonly InternalToolsButtonTool[];
  readonly handleInternalToolChange: (toolKey: string, enabled: boolean) => void;
  readonly isUpdatingInternalToolsConfig: boolean;
  readonly getInternalToolsForSend: () => Promise<readonly string[]>;
}

/**
 * The meta a chat starts from. A NEW chat (no conversation yet, not an agent's test chat, no `internal_tools` of its
 * own) starts with the person's Default Modules for chats (#3717, Settings › General): the modules they switched on,
 * that this deployment offers and can run. An existing conversation keeps its own list.
 */
function useNewChatSeed(
  conversationId: ChatId | undefined,
  conversationMeta: Readonly<Record<string, unknown>> | undefined,
  isAgentsPage: boolean | undefined,
  offered: readonly { readonly name: string; readonly available: boolean }[],
): { readonly meta: Readonly<Record<string, unknown>>; readonly defaultsKey: string | undefined; readonly isSeedPending: boolean } {
  const isNewChat = conversationId === undefined && !isAgentsPage && !Array.isArray(conversationMeta?.['internal_tools']);
  const defaults = useDefaultModules('chat', isNewChat);
  const meta = useMemo(() => {
    const seed = isNewChat && defaults !== undefined ? seedableDefaultModules(defaults, offered) : [];
    return seed.length > 0 ? { ...conversationMeta, internal_tools: seed } : (conversationMeta ?? EMPTY_META);
  }, [isNewChat, defaults, offered, conversationMeta]);
  return { meta, defaultsKey: isNewChat && defaults !== undefined ? defaults.join(',') : undefined, isSeedPending: isNewChat && defaults === undefined };
}

const EMPTY_META: Readonly<Record<string, unknown>> = {};

export function useChatBoxInternalTools({
  conversationId,
  conversationMeta,
  projectId,
  isAgentsPage,
}: UseChatBoxInternalToolsParams): UseChatBoxInternalToolsResult {
  const { mutateAsync: editConversation } = conversationApi.useEdit();
  const scope = `${String(projectId)}:${String(conversationId)}`;
  const availableInternalTools = agentEditorHooks.useAvailableInternalTools({ includeAgentOnly: !!isAgentsPage, projectId });
  const { meta: initialMeta, defaultsKey, isSeedPending } = useNewChatSeed(conversationId, conversationMeta, isAgentsPage, availableInternalTools);
  const state = useRef({ scope, meta: initialMeta, persistedMeta: initialMeta, pending: Promise.resolve(), revision: 0 });
  const [meta, setMeta] = useState(initialMeta);
  const [pendingCount, setPendingCount] = useState(0);
  const source = useRef({ scope, conversationMeta, defaultsKey });
  useEffect(() => {
    const previous = source.current;
    const sameSource = previous.scope === scope && previous.conversationMeta === conversationMeta;
    // Defaults that were already read and are now different (changed in Settings while this new chat stayed mounted)
    // re-seed it. Defaults or capabilities that only arrived late do not: a choice the person already made stands.
    const defaultsChanged = previous.defaultsKey !== undefined && previous.defaultsKey !== defaultsKey;
    source.current = { scope, conversationMeta, defaultsKey };
    if (sameSource && !defaultsChanged && state.current.revision > 0) return;
    state.current = { scope, meta: initialMeta, persistedMeta: initialMeta, pending: Promise.resolve(), revision: 0 };
    setMeta(initialMeta);
    setPendingCount(0);
  }, [scope, conversationMeta, initialMeta, defaultsKey]);

  const capabilities = useRuntimeCapabilities(projectId);
  // Tools this deployment cannot run, once its capabilities are known: never switched on, never sent (issue 3362).
  const unavailable = useRef<ReadonlySet<string>>(new Set());
  unavailable.current = useMemo(
    () => new Set(capabilities === undefined ? [] : availableInternalTools.filter((tool) => !tool.available).map((tool) => tool.name)),
    [capabilities, availableInternalTools],
  );

  const handleInternalToolChange = useCallback((key: string, enabled: boolean) => {
    if (enabled && unavailable.current.has(key)) return;
    const current = state.current;
    const previous = current.meta;
    const tools = normalizeInternalToolNames(previous['internal_tools']);
    const next = { ...previous, internal_tools: enabled ? [...new Set([...tools, key])] : tools.filter((tool) => tool !== key) };
    current.meta = next;
    const revision = ++current.revision;
    setMeta(next);
    if (conversationId === undefined || projectId === undefined) return;
    setPendingCount((count) => count + 1);
    current.pending = current.pending.catch(() => undefined).then(async () => {
      await editConversation({ projectId, id: conversationId, meta: next });
      current.persistedMeta = next;
    }).catch((error: unknown) => {
      if (state.current === current && current.revision === revision) {
        current.meta = current.persistedMeta;
        setMeta(current.persistedMeta);
      }
      throw error;
    }).finally(() => {
      if (state.current === current) setPendingCount((count) => count - 1);
    });
    // Keep failures observable by the send barrier without an unhandled rejection.
    void current.pending.catch(() => undefined);
  }, [conversationId, projectId, editConversation]);

  const queryClient = useQueryClient();
  // A new chat whose profile is not read yet has no list to send: an empty one would lose the person's defaults (issue 3935).
  const seedPending = useRef({ isPending: false, offered: availableInternalTools });
  seedPending.current = { isPending: isSeedPending, offered: availableInternalTools };

  const getInternalToolsForSend = useCallback(async () => {
    if (seedPending.current.isPending && state.current.revision === 0) {
      const sentFrom = state.current.scope;
      const defaults = await fetchDefaultModules(queryClient, 'chat');
      if (state.current.scope !== sentFrom) throw new Error('Conversation changed before sending');
      // A switch the person used while the profile was read stands.
      if (state.current.revision === 0) return seedableDefaultModules(defaults, seedPending.current.offered).filter((tool) => !unavailable.current.has(tool));
    }
    const current = state.current;
    let pending;
    do {
      pending = current.pending;
      await pending;
    } while (pending !== current.pending);
    if (state.current !== current) throw new Error('Conversation changed before sending');
    return normalizeInternalToolNames(current.meta['internal_tools']).filter((tool) => !unavailable.current.has(tool));
  }, [queryClient]);

  const normalizedTools = useMemo(() => new Set(normalizeInternalToolNames(meta['internal_tools'])), [meta]);
  const internalToolsButtonTools = useMemo(
    () =>
      availableInternalTools.map((tool): InternalToolsButtonTool => ({
        key: tool.name,
        label: tool.title,
        // An unavailable tool reads as off even when the conversation has it on: it will not run (issue 3362).
        enabled: tool.available && normalizedTools.has(tool.name),
        available: tool.available,
        ...(tool.unavailableReason !== undefined ? { unavailableReason: tool.unavailableReason } : {}),
      })),
    [availableInternalTools, normalizedTools],
  );

  return { internalToolsButtonTools, handleInternalToolChange, isUpdatingInternalToolsConfig: pendingCount > 0, getInternalToolsForSend };
}
