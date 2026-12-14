import { useCallback, useMemo, useState } from 'react';

import { t } from '@/shared/i18n';
import { fromUnixTime } from 'date-fns';

import { ROLES, WELCOME_MESSAGE_ID } from '@/shared/lib/enums';
import type { Message } from '@/entities/message';

import { useIndexHistoryConversationDetailsQuery } from '../../api/indexesApi';
import type { ConversationDetailsWire } from '../../api/indexesApi';
import { useIndexesStore } from '../../model/indexesStore';
import { IndexStatuses, RUNNABLE_INDEX_STATUSES } from '../constants/indexDetails.constants';
import { resolveIndexingReport } from '../helpers/indexingReport.serialize';
import { convertConversationToChatHistory } from '../helpers/conversationHistory.local';
import { useSelectedProjectId } from './useSelectedProjectId';

/**
 * Port of `apps/elitea-ui/src/[fsd]/features/toolkits/indexes/lib/hooks/
 * useIndexHistory.hooks.js` (unit A4a). Drives the index-details "History"
 * tab and the in-progress-reindex-recovery flow.
 *
 * Two real deviations from the baseline, both disclosed:
 *
 *  - `RunHistoryApi.useLazyGetRunHistoryDetailsQuery` (Redux/RTK Query,
 *    lazy) becomes `useIndexHistoryConversationDetailsQuery` (TanStack
 *    Query) from this sub-unit's own `../../api/indexesApi.ts` — see that
 *    file's own doc comment for why (`entities/run-history` does not exist
 *    in this app). TanStack Query has no "lazy" query primitive the way RTK
 *    Query does; the `enabled` flag this hook computes below is the direct
 *    substitute — the query only actually fires once `enabled` is true,
 *    same effective behaviour as the baseline's imperative
 *    `fetchConversationDetails(...)` calls.
 *  - `ToolkitsHelpers.prettifyToolkitConversation` (baseline:
 *    `features/toolkits/lib/helpers`, applied to the non-mock branch) is
 *    NOT applied here. It operates on the baseline's snake_case
 *    `message_items` field; `entities/message`'s port of the underlying
 *    normalizer deliberately renamed that to camelCase `messageItems` (a
 *    disclosed, already-accepted rename — see `entities/message/model/
 *    types.ts`'s `MessageBase`). Calling the old function against the new
 *    shape would silently no-op (reading `undefined.map`) or throw. It is a
 *    cosmetic markdown-cleanup pass over toolkit test-output message
 *    content, not core data flow, so this hook returns the normalized
 *    messages unprettified rather than risk either failure mode.
 *
 * `selectHistoryItem`/`selectedHistoryItem` now come from
 * `../../model/indexesStore.ts` (zustand) instead of `useSelector` — see
 * that file's own doc comment.
 */

export interface ProgressHistoryOptions {
  readonly shouldRecover?: boolean;
  readonly conversationId?: string;
}

export interface UseIndexHistoryResult {
  readonly isHistoryMode: boolean;
  readonly isHistoryLoading: boolean;
  readonly historyMessages: readonly Message[];
  readonly historyConversation: ConversationDetailsWire | null;
  readonly needGenerateProgressingIndexHistory: boolean;
  readonly conversationDetails: ConversationDetailsWire | undefined;
  readonly setProgressingIndexHistoryRecovered: (value: boolean) => void;
}

// The permanent first entry of an index and a stopped run carry no "reindexed"
// pair: a "Successfully reindexed" line with zeros there contradicts the failed
// run recorded right after it. A stopped run that wrote documents says how many.
function countlessHistoryText(state: unknown, indexed: unknown): string | undefined {
  if (state === IndexStatuses.created) return t('features.toolkits.indexHistory.created', 'The index was created. No indexing run has finished yet.');
  if (state !== IndexStatuses.cancelled) return undefined;
  return typeof indexed === 'number' && indexed > 0
    ? t('features.toolkits.indexHistory.stoppedWithCount', 'Indexing was stopped before it finished. Documents indexed: {{count}}.', { count: indexed })
    : t('features.toolkits.indexHistory.stopped', 'Indexing was stopped before it finished.');
}

function getCountlessHistoryMessage(item: Record<string, unknown>, isFailed: boolean): Message[] | undefined {
  const content = countlessHistoryText(item['state'], runIndexedCount(item));
  const updatedOn = item['updated_on'];
  if (content === undefined || isFailed) return undefined;
  return [
    {
      id: WELCOME_MESSAGE_ID,
      role: ROLES.Assistant,
      content,
      ...(typeof updatedOn === 'number' ? { createdAt: new Date(fromUnixTime(updatedOn)).toISOString() } : {}),
    },
  ];
}

// Main writes one scheduler-originated failure entry, a schedule that could
// not start its run (indexregistry.RecordScheduledFailure), and it always
// carries `schedule_effect_id`. A run that did start, by a person or by a
// schedule, records an ordinary run entry with no marker, so "The indexing
// run failed." is true of it either way; "scheduled reindexing" on a manual
// run misled the person who started it (#3400).
function failedRunSummary(item: Record<string, unknown>): string {
  return typeof item['schedule_effect_id'] === 'string'
    ? t('features.toolkits.indexHistory.scheduledFailed', 'The system encountered an issue and was unable to complete the scheduled reindexing operation')
    : t('features.toolkits.indexHistory.runFailed', 'The indexing run failed.');
}

// The reference an administrator looks the failed run up by in the service
// logs: the run's execution, else its task, else its correlation id (#3400).
// "Details for support" said "No error reference is available" without it.
function runSupportReference(item: Record<string, unknown>): string | undefined {
  return [item['execution_id'], item['task_id'], item['correlation_id']].find(
    (value): value is string => typeof value === 'string' && value.trim() !== '',
  );
}

// A failed run's trace (the stored error, else the summary) and its support
// reference, carried as the answer's `taskId` like a chat failure's.
function failureFields(item: Record<string, unknown>, isFailed: boolean, summary: string): { readonly exception?: unknown; readonly taskId?: string } {
  if (!isFailed) return {};
  const reference = runSupportReference(item);
  return { exception: item['error'] ?? summary, ...(reference !== undefined ? { taskId: reference } : {}) };
}

/** The selected entry's flag, set by `IndexHistory`, for "the index's first finished run". */
export const INITIAL_RUN_KEY = 'is_initial_index';

/**
 * Issue 3703 (v1 parity, `IndexHistory.jsx`'s `isInitialIndex`): the first
 * run that finished is the index's initial build ("Successfully indexed"),
 * every later one a reindex. Found by POSITION in `history`, which main
 * serves oldest-first, and matched by identity: two runs that finish in the
 * same second must not both read as the first. A failed or stopped run before
 * it built nothing, so the first success still is the initial build. A
 * history entry says nothing about who started a run, so neither message
 * says "by schedule".
 */
export function withInitialRunFlag(
  history: readonly { readonly state?: string; readonly updated_on: number }[],
  item: { readonly state?: string; readonly updated_on: number },
): Record<string, unknown> {
  const first = history.find((entry) => RUNNABLE_INDEX_STATUSES.includes(entry.state ?? ''));
  return { ...item, [INITIAL_RUN_KEY]: first !== undefined && first === item };
}

function finiteCount(...candidates: unknown[]): number {
  const found = candidates.find((value): value is number => typeof value === 'number' && Number.isFinite(value));
  return found ?? 0;
}

// The run's own counts: the entry's report totals (main serves them, and
// `total`, on every run entry). The flat `indexed` is never read: on an
// entry without a run record it is the INDEX's total, not the run's
// (`indexregistry.Metadata`). `updated` is the run's own count. Never
// `undefined` (issue 3703).
function runTotals(item: Record<string, unknown>): { readonly indexed: number; readonly total: number } | undefined {
  const report = resolveIndexingReport(item);
  return report !== null && !report.isLegacy ? report.totals : undefined;
}

function runIndexedCount(item: Record<string, unknown>): number {
  return finiteCount(runTotals(item)?.indexed, item['updated']);
}

function runCountsJson(item: Record<string, unknown>): string {
  const indexed = runIndexedCount(item);
  const total = finiteCount(item['total'], runTotals(item)?.total, indexed);
  return `{ "indexed": ${String(indexed)}, "total": ${String(total)} }`;
}

function finishedRunSummary(isPartlyOk: boolean, isInitial: boolean): string {
  if (isPartlyOk) return t('features.toolkits.indexHistory.partlyIndexed', 'Partially indexed');
  return isInitial
    ? t('features.toolkits.indexHistory.indexed', 'Successfully indexed')
    : t('features.toolkits.indexHistory.reindexed', 'Successfully reindexed');
}

function getHistoryMockMessage(
  showMockMessage: boolean,
  indexHistoryItem: Record<string, unknown> | null,
): Message[] {
  if (!showMockMessage || !indexHistoryItem) return [];

  const state = indexHistoryItem['state'];
  const isFailed = state === IndexStatuses.fail;

  const countless = getCountlessHistoryMessage(indexHistoryItem, isFailed);
  if (countless) return countless;

  const failedSummary = failedRunSummary(indexHistoryItem);
  const executionSummary = isFailed
    ? failedSummary
    : finishedRunSummary(state === IndexStatuses.partlyOk, indexHistoryItem[INITIAL_RUN_KEY] === true);
  const updatedOn = indexHistoryItem['updated_on'] as number | undefined;

  return [
    {
      id: WELCOME_MESSAGE_ID,
      role: ROLES.Assistant,
      content: isFailed ? executionSummary : `${executionSummary}\n\n\`\`\`json\n${runCountsJson(indexHistoryItem)}\n\`\`\``,
      ...(updatedOn !== undefined ? { createdAt: new Date(fromUnixTime(updatedOn)).toISOString() } : {}),
      ...failureFields(indexHistoryItem, isFailed, failedSummary),
    },
  ];
}

export function useIndexHistory(progressHistoryOptions: ProgressHistoryOptions | null = null): UseIndexHistoryResult {
  const projectId = useSelectedProjectId();

  const indexHistoryItem = useIndexesStore((state) => state.selectedHistoryItem);
  const isHistoryMode = Boolean(indexHistoryItem);

  const [progressingIndexHistoryRecovered, setProgressingIndexHistoryRecovered] = useState(false);

  const allowProgressingIndexHistoryRecovering =
    Boolean(progressHistoryOptions?.shouldRecover) && !progressingIndexHistoryRecovered;

  const historyConversationId = indexHistoryItem?.['conversation_id'] as string | null | undefined;

  const activeConversationId = allowProgressingIndexHistoryRecovering
    ? progressHistoryOptions?.conversationId
    : isHistoryMode && historyConversationId
      ? historyConversationId
      : undefined;

  const {
    data: conversationDetails,
    isFetching: isConversationDetailsFetching,
  } = useIndexHistoryConversationDetailsQuery(
    { projectId, conversationId: activeConversationId },
    { enabled: activeConversationId !== undefined },
  );

  const getHistoryMockMessageMemo = useCallback(
    (showMockMessage: boolean) => getHistoryMockMessage(showMockMessage, indexHistoryItem),
    [indexHistoryItem],
  );

  const { isHistoryLoading, historyMessages, historyConversation } = useMemo(() => {
    const showMockMessage = isHistoryMode && (historyConversationId === null || Boolean(indexHistoryItem?.['error']));

    // BUG FIX (found while writing tests for a sibling consumer,
    // `features/toolkits/lib/hooks/useToolkitChat.hooks.ts`'s in-progress-
    // index-recovery effect): this used to be `isHistoryMode ? (conversationDetails
    // ?? null) : null` -- gating `conversation` on the "History" tab being open.
    // But this hook also derives `activeConversationId` (and fires the SAME
    // query) for the reindex-recovery path (`allowProgressingIndexHistoryRecovering`
    // above), where `indexHistoryItem` is null (the user never opened the History
    // tab) and so `isHistoryMode` is false. During recovery the old gate forced
    // `conversation` to `null` even once `conversationDetails` had genuinely
    // resolved, so `historyMessages` always came out `[]` -- silently discarding a
    // successfully recovered conversation's real messages. `conversationDetails`
    // is keyed per-`conversationId` in its own query key
    // (`indexesApi.ts`'s `useIndexHistoryConversationDetailsQuery`), so it can
    // never hold stale data for an unrelated conversation here; using it directly,
    // unconditionally, is exactly as safe as the old `isHistoryMode`-gated read
    // was for the History-tab case (identical result there: `isHistoryMode` was
    // already true whenever this file's own History-tab flow set
    // `activeConversationId`) and additionally correct for the recovery case.
    const conversation = conversationDetails ?? null;

    const currentConversationMessages = conversation
      ? convertConversationToChatHistory(conversation)
      : getHistoryMockMessageMemo(showMockMessage);

    return {
      isHistoryLoading: isConversationDetailsFetching,
      historyMessages: currentConversationMessages,
      historyConversation: conversation,
    };
  }, [isHistoryMode, isConversationDetailsFetching, indexHistoryItem, historyConversationId, conversationDetails, getHistoryMockMessageMemo]);

  const needGenerateProgressingIndexHistory =
    allowProgressingIndexHistoryRecovering &&
    conversationDetails !== undefined &&
    !isConversationDetailsFetching &&
    !progressingIndexHistoryRecovered;

  return {
    isHistoryMode,
    isHistoryLoading,
    historyMessages,
    historyConversation,
    needGenerateProgressingIndexHistory,
    conversationDetails,
    setProgressingIndexHistoryRecovered,
  };
}
