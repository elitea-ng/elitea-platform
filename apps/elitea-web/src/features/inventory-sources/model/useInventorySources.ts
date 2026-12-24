/**
 * The sources screen's data: what this toolkit ingests from, and how each one
 * went.
 *
 * THREE READS, JOINED, and none of them is optional:
 *
 *   the toolkit's own settings   which sources exist at all, and their
 *                                per-source branch and patterns
 *   the project's toolkit list   what each source is CALLED; a bare id is not
 *                                something a user recognises
 *   `get_sources_status`         whether it has been ingested, and what came
 *                                out
 *
 * WHILE A RUN IS GOING, THE INGESTION STATUS IS READ AGAIN every few seconds
 * (issue 3924). The engine writes the run's progress on the source's status
 * row, so this is how every viewer — a reloaded tab, a second user — sees it.
 * Only then: each read is an invocation on the engine. When the run ends the
 * source statuses are read again, so the row's chip and counts move on too.
 *
 * The JOIN itself is `lib/joinSources.ts`, deliberately outside this hook: a
 * row rendered with the wrong status, or a row silently dropped, is a screen
 * that reads perfectly and says something false, and a pure function with its
 * own tests is the way to hold that.
 */
import { useEffect, useMemo, useRef } from 'react';

import {
  INVENTORY_FAMILY,
  INVENTORY_SEARCH_FAMILY,
  inventoryConfig,
  inventoryDocuments,
  useInventoryTool,
  useSourceToolkitNames,
  type IngestionStatus,
  type InventorySource,
  type InventoryTarget,
} from '@/entities/inventory';

import { joinSources, type ConfiguredSource } from '../lib/joinSources';

/** What the sources panel renders. */
export interface InventorySourcesView {
  readonly sources: readonly InventorySource[];
  readonly ingestion: IngestionStatus;
  readonly isPending: boolean;
  /** The status read failed. The configured sources are still listed. */
  readonly statusError: string | null;
}

/** How often the ingestion status is read while a run is going. */
export const LIVE_STATUS_POLL_MS = 4000;

function messageOf(error: unknown): string | null {
  return error instanceof Error && error.message !== '' ? error.message : null;
}

export function useInventorySources(
  target: InventoryTarget,
  options: {
    readonly enabled?: boolean;
    /** This browser started a run that is still going: poll before the status says so. */
    readonly live?: boolean;
  } = {},
): InventorySourcesView {
  const enabled = options.enabled ?? true;
  const names = useSourceToolkitNames(target.projectId);
  const statuses = useInventoryTool(target, INVENTORY_FAMILY, 'get_sources_status', {}, { enabled });
  // The commit and time of each source's last completed run (issue 4210). It
  // is a tool of the read family. A refused or failed read costs the rows
  // their commit line, never their existence.
  const indexed = useInventoryTool(target, INVENTORY_SEARCH_FAMILY, 'get_index_status', {}, { enabled });
  // The status's own answer decides whether to keep polling: a run this
  // browser did not start is found by the first read, and polled from there.
  const live = options.live ?? false;
  const ingestion = useInventoryTool(target, INVENTORY_FAMILY, 'get_ingestion_status', {}, {
    enabled,
    refetchInterval: (last) =>
      live || inventoryDocuments.ingestionStatus(last?.document).running ? LIVE_STATUS_POLL_MS : false,
  });
  const ingestionStatus = inventoryDocuments.ingestionStatus(ingestion.data?.document);

  // A run that ended while this screen watched it: its row's status and
  // counts changed too.
  const wasRunning = useRef(false);
  const refetchStatuses = statuses.refetch;
  const refetchIndexed = indexed.refetch;
  useEffect(() => {
    if (wasRunning.current && !ingestionStatus.running) {
      void refetchStatuses();
      void refetchIndexed();
    }
    wasRunning.current = ingestionStatus.running;
  }, [ingestionStatus.running, refetchStatuses, refetchIndexed]);

  const configured = useMemo<readonly ConfiguredSource[]>(() => {
    return inventoryConfig.sourceIds(target.settings).map((toolkitId) => {
      const known = names.data?.get(toolkitId);
      const config = inventoryConfig.sourceConfig(target.settings, toolkitId);
      return {
        toolkitId,
        name: known?.name ?? '',
        type: known?.type ?? '',
        branch: config.branch,
        filePatterns: config.filePatterns,
        excludePatterns: config.excludePatterns,
        preset: config.preset,
        autoRefresh: config.autoRefresh,
        minIntervalMinutes: config.minIntervalMinutes,
        refreshReason: config.refreshReason,
        refreshCheckedAt: config.refreshCheckedAt,
      };
    });
  }, [names.data, target.settings]);

  const sources = useMemo(
    () =>
      joinSources(
        configured,
        inventoryDocuments.sourceStatuses(statuses.data?.document),
        inventoryDocuments.indexStatuses(indexed.data?.document),
      ),
    [configured, statuses.data, indexed.data],
  );

  return {
    sources,
    // A document that never arrived reads as `running: false` rather than as
    // an absent value: "no ingestion is running" is the honest reading of a
    // status nobody could obtain, and it is what the panel must render.
    ingestion: ingestionStatus,
    // The NAMES query is not part of pending: a listing that is still loading
    // costs the rows their labels, not their existence, and waiting for it
    // would leave the panel blank while the ids are already known.
    isPending: enabled && statuses.isPending,
    statusError: messageOf(statuses.error),
  };
}
