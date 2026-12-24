/**
 * model/useExternalWaits.ts — the live data of one answer's "wait for CI"
 * cards (ADR-0045 Amendment 1, story C3, issue 4122).
 *
 * While the answer holds a waiting card, the hook reads the response's open
 * waits (`GET …/external-waits`) when a card appears and whenever the project
 * stream re-opens, and folds each poll in from the project-plane event
 * `agent_external_wait_updated` (at most one per poll) without a refetch. The
 * card itself leaves with `agent_hitl_resolved`, which the interrupt ledger
 * already handles. Check now and Continue now are one attempt each: a 429
 * names the seconds until the next check, a 409 means the wait ended
 * elsewhere (quiet: the list is read again), a 403 is shown as such.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import { useSharedEventSource } from '@/shared/api/sse';
import { getConfig } from '@/shared/config';

import { checkExternalWait, continueExternalWait, listExternalWaits, type ExternalWaitRefusal } from '../api/externalWaitApi';
import {
  applyExternalWaitEvent,
  matchWaitsToCards,
  readExternalWaitEvent,
  type ExternalWait,
  type ExternalWaitCardState,
  type WaitCardRef,
} from '../lib/externalWait';
import type { ProjectId } from '@elitea/client-core/ids';

/** The SSE `event:` name Main publishes on the project plane after each poll of a wait. */
export const EXTERNAL_WAIT_UPDATED_EVENT = 'agent_external_wait_updated';
const PROJECT_EVENTS_PATH = '/events/prompt_lib';

export interface ExternalWaitsModel {
  readonly stateOf: (interruptKey: string) => ExternalWaitCardState;
  readonly check: (interruptKey: string) => void;
  readonly continueNow: (interruptKey: string) => void;
}

export interface UseExternalWaitsParams {
  readonly projectId: ProjectId | undefined;
  readonly messageId: string;
  readonly cards: readonly (WaitCardRef & { readonly interrupt_key: string })[];
}

interface Local {
  readonly busy?: 'check' | 'continue';
  readonly retryAt?: number;
  readonly notice?: ExternalWaitRefusal;
  readonly continued?: boolean;
}

const EMPTY: ReadonlyMap<string, ExternalWait> = new Map();

export function useExternalWaits({ projectId, messageId, cards }: UseExternalWaitsParams): ExternalWaitsModel {
  const [waits, setWaits] = useState<readonly ExternalWait[]>([]);
  const [local, setLocal] = useState<Readonly<Record<string, Local>>>({});
  const cardsKey = cards.map((card) => card.interrupt_key).join('\u0000');

  const refresh = useCallback(async (): Promise<void> => {
    const listed = await listExternalWaits(projectId, messageId);
    if (listed !== undefined) setWaits(listed);
  }, [projectId, messageId]);

  // A card appeared: read what it waits for.
  useEffect(() => {
    if (cardsKey !== '') void refresh();
  }, [cardsKey, refresh]);

  const config = getConfig();
  const serverUrl = config.status === 'ok' ? config.config.vite_server_url : null;
  const project = projectId === undefined ? '' : String(projectId);
  const streamUrl = cardsKey !== '' && project !== '' && serverUrl ? `${serverUrl}${PROJECT_EVENTS_PATH}/${encodeURIComponent(project)}` : null;
  // The first open needs no read (the effect above did it); a re-open may have missed polls.
  const openedRef = useRef<string | null>(null);
  const onOpen = useCallback((): void => {
    if (openedRef.current !== streamUrl) {
      openedRef.current = streamUrl;
      return;
    }
    void refresh();
  }, [streamUrl, refresh]);

  useSharedEventSource(streamUrl, `external_wait:${messageId}`, {
    [EXTERNAL_WAIT_UPDATED_EVENT]: (event: MessageEvent) => {
      const update = readExternalWaitEvent(event.data);
      if (update?.root_response_id.toLowerCase() !== messageId.toLowerCase()) return;
      setWaits((previous) => applyExternalWaitEvent(previous, update));
    },
  }, { onOpen });

  const matched = useMemo(() => (waits.length === 0 ? EMPTY : matchWaitsToCards(waits, cards)), [waits, cards]);
  const patch = useCallback((interruptKey: string, next: Local): void => setLocal((previous) => ({ ...previous, [interruptKey]: next })), []);

  const check = useCallback((interruptKey: string): void => {
    const wait = matched.get(interruptKey);
    if (!wait || local[interruptKey]?.busy) return;
    patch(interruptKey, { ...local[interruptKey], busy: 'check' });
    void checkExternalWait(projectId, messageId, wait.wait_id).then((outcome) => {
      if (outcome.kind === 'checked') {
        setWaits((previous) => applyExternalWaitEvent(previous, { wait_id: wait.wait_id, last_checked_at: outcome.answer.last_checked_at, checks: outcome.answer.checks ?? wait.checks }));
        patch(interruptKey, {});
        if (outcome.answer.state === 'decided') void refresh();
      } else if (outcome.kind === 'too_soon') {
        patch(interruptKey, { retryAt: Date.now() + outcome.retryAfterSeconds * 1000 });
      } else if (outcome.kind === 'closed') {
        patch(interruptKey, {});
        void refresh();
      } else {
        patch(interruptKey, { notice: outcome.reason });
        if (outcome.reason === 'not_found') void refresh();
      }
    });
  }, [matched, local, patch, projectId, messageId, refresh]);

  const continueNow = useCallback((interruptKey: string): void => {
    const wait = matched.get(interruptKey);
    if (!wait || local[interruptKey]?.busy) return;
    patch(interruptKey, { ...local[interruptKey], busy: 'continue' });
    void continueExternalWait(projectId, messageId, wait.wait_id).then((outcome) => {
      if (outcome.kind === 'continued') patch(interruptKey, { continued: true });
      else if (outcome.kind === 'closed') {
        patch(interruptKey, {});
        void refresh();
      } else patch(interruptKey, { notice: outcome.reason });
    });
  }, [matched, local, patch, projectId, messageId, refresh]);

  const stateOf = useCallback((interruptKey: string): ExternalWaitCardState => {
    const own = local[interruptKey] ?? {};
    return { wait: matched.get(interruptKey), busy: own.busy, retryAt: own.retryAt, notice: own.notice, continued: own.continued === true };
  }, [local, matched]);

  return useMemo(() => ({ stateOf, check, continueNow }), [stateOf, check, continueNow]);
}
