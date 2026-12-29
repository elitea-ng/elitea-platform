import { useQueryClient } from '@tanstack/react-query';
import { router } from 'expo-router';
import { useEffect, useRef, useState } from 'react';
import { Alert, BackHandler } from 'react-native';

import type { ObjectId } from '@/api/ids';
import { useAgents } from '@/api/queries/agents';
import { prefetchDefaultSearch } from '@/api/queries/defaultSearch';
import { useModels } from '@/api/queries/models';
import { agentChoice, cannotStartReason, modelChoice, type Choice } from '@/features/chat/newChat/choice';
import { useStartChat, type StartPlan } from '@/features/chat/newChat/useStartChat';
import { composerDrafts, draftKey } from '@/features/chat/composerDrafts';
import { markAgentStarted, markThenDone, readHandoff } from '@/features/intents/intentHandoff';
import { MAX_PREFILL } from '@/features/intents/intentRouter';
import { useOnline } from '@/lib/network';
import { useLockCovers } from '@/security/lock/useLockController';

/**
 * New chat's state: what the first message goes to (the project default until the user picks),
 * whether the list is open, and what Send / Attach do. Nothing is created until one of them.
 *
 * `intent` is the id of an in-memory hand-over (src/features/intents/intentHandoff.ts), never an
 * agent or text from a URL: its agent is preselected (not started) when it is listed in this
 * project and the app is unlocked, its question goes in the text field (never sent by itself),
 * and its Home action runs once.
 */
export function useNewChat(projectId: ObjectId, intent: string | undefined) {
  const handoff = readHandoff(intent);
  const prefill = handoff?.prefill != null && handoff.prefill.trim() !== '' ? handoff.prefill.slice(0, MAX_PREFILL) : null;
  const wanted = handoff?.agent != null && handoff.agent.projectId === projectId ? handoff.agent.agentId : null;
  const lockCovers = useLockCovers();
  const online = useOnline();
  const models = useModels(projectId);
  const defaultModel = models.data?.defaultModel ?? null;
  const [chosen, setChosen] = useState<Choice | null>(null);
  const [listOpen, setListOpen] = useState(false);
  // The Home action ("dictate", "photo", "file"): taken once, now that this screen is open.
  const [then] = useState(() => {
    const action = readHandoff(intent)?.then ?? null;
    if (action !== null) markThenDone(intent);
    return action;
  });

  const listed = useAgents(wanted !== null ? projectId : null, '');
  const siriAgent = wanted !== null ? listed.data?.find((a) => a.id === wanted) : undefined;
  const [preselected, setPreselected] = useState(false);
  if (!preselected && siriAgent !== undefined && !lockCovers) {
    setPreselected(true);
    setChosen(agentChoice(siriAgent));
  }
  useEffect(() => {
    if (preselected) markAgentStarted(intent);
  }, [preselected, intent]);

  const target = chosen ?? (defaultModel ? modelChoice(defaultModel) : null);
  const waitingForAgent = wanted !== null && listed.isLoading && !preselected;
  const noDefault = chosen === null && !waitingForAgent && (models.isError || (models.isSuccess && defaultModel === null));
  const picking = listOpen || noDefault;

  const pick = (choice: Choice) => {
    const isDefault = choice.kind === 'model' && defaultModel !== null && choice.model.name === defaultModel.name && choice.model.projectId === defaultModel.projectId;
    setChosen(isDefault ? null : choice);
    setListOpen(false);
  };
  const cancel = () => {
    setListOpen(false);
    // With nothing to talk to there is nothing to go back to: leave.
    if (noDefault && router.canGoBack()) router.back();
  };
  useEffect(() => {
    if (!listOpen) return;
    const subscription = BackHandler.addEventListener('hardwareBackPress', () => {
      setListOpen(false);
      return true;
    });
    return () => subscription.remove();
  }, [listOpen]);

  const queryClient = useQueryClient();
  useEffect(() => prefetchDefaultSearch(queryClient, projectId), [queryClient, projectId]);

  const startChat = useStartChat(projectId);
  const start = async (plan: StartPlan): Promise<string | null> => {
    const reason = cannotStartReason({ online, target, loading: models.isLoading, waitingForAgent });
    if (reason !== null || target === null) return reason ?? 'Choose an agent or a model first.';
    const problem = await startChat(target, plan);
    // The typed text travelled with the attach; the next New chat starts empty.
    if (problem === null && plan.kind === 'attach') composerDrafts.set(draftKey(projectId, null), '');
    return problem;
  };

  // Home's photo / file chips: the picker needs a conversation to store the file in, so this one is made at once.
  const attachRan = useRef(false);
  const attachSource = then === 'photos' || then === 'files' ? then : null;
  useEffect(() => {
    if (attachSource === null || attachRan.current || picking || target === null) return;
    attachRan.current = true;
    void start({ kind: 'attach', source: attachSource, text: prefill ?? '' }).then((problem) => {
      if (problem !== null) Alert.alert("Couldn't start the chat", problem);
    });
  });

  return { target, chosen, picking, openList: () => setListOpen(true), pick, cancel, start, prefill, autoDictate: then === 'dictate' };
}
