/**
 * The Sources tab's wiring and the header's summary, out of the workspace's
 * root so the root reads as the layout it is.
 *
 * Moved verbatim from `InventoryWorkspace.tsx` (#3972); the reasoning below
 * is the one that was there.
 */
import { useCallback, useMemo } from 'react';

import {
  INVENTORY_FAMILY,
  inventoryConfig,
  useInventoryTool,
  useSourceToolkitNames,
  type InventorySettings,
  type InventoryTarget,
} from '@/entities/inventory';
import {
  SOURCE_TOOLKIT_TYPES,
  sameRepositorySources,
  useIngestionRun,
  useInventorySources,
  useSaveSources,
  type SourceCandidate,
} from '@/features/inventory-sources';

import { headerSummary } from '../lib/headerSummary';

export function useWorkspaceSources(
  target: InventoryTarget,
  toolkit: Readonly<Record<string, unknown>>,
  options: { readonly open: boolean; readonly onGraphChanged: () => void },
) {
  const { projectId, toolkitId, settings } = target;
  const settingsValue: InventorySettings = settings;
  const ingestion = useIngestionRun(target, options.onGraphChanged);
  // A run this browser started is polled for its progress at once (issue 3924).
  const sources = useInventorySources(target, {
    enabled: options.open,
    live: ingestion.runningSourceId !== null,
  });
  const saveSources = useSaveSources();
  const projectToolkits = useSourceToolkitNames(projectId);

  const configuredSourceIds = useMemo(() => inventoryConfig.sourceIds(settingsValue), [settingsValue]);

  // The header's counts come from the SAME read the Sources tab makes (one
  // query key, so one invocation), kept on while another tab is open because
  // the header is on screen on every tab.
  const statusRead = useInventoryTool(target, INVENTORY_FAMILY, 'get_sources_status', {});
  // `sources` reads the same query's cached answer even while its tab is
  // closed (a disabled query still returns cached data), so the header joins
  // the statuses exactly as the Sources tab does.
  const summary = useMemo(
    () => headerSummary(sources.sources, statusRead.data !== undefined),
    [sources.sources, statusRead.data],
  );

  /**
   * Every repository toolkit in the project that is not already a source.
   *
   * The Inventory toolkit ITSELF is excluded by the type filter — it is of
   * type `inventory`, not one of the four the descriptor admits — so no
   * separate guard is needed against an inventory ingesting itself.
   */
  const candidates = useMemo<readonly SourceCandidate[]>(() => {
    const rows: SourceCandidate[] = [];
    const toolkits = projectToolkits.data;
    if (toolkits === undefined) return rows;
    for (const [id, row] of toolkits) {
      if (!SOURCE_TOOLKIT_TYPES.includes(row.type.toLowerCase())) continue;
      if (configuredSourceIds.includes(id)) continue;
      // Flagged when a source already reads its repository and branch (issue 3924).
      const sameRepositoryAs = sameRepositorySources(row, configuredSourceIds, toolkits, settingsValue);
      rows.push({ id, name: row.name, type: row.type, sameRepositoryAs });
    }
    return rows;
  }, [projectToolkits.data, configuredSourceIds, settingsValue]);

  /**
   * Whether every eligible toolkit is already a source.
   *
   * A DIFFERENT MESSAGE from "there is nothing to add": one says go and create
   * a repository toolkit, the other says you already added them all, and a
   * dialog that showed the first to a user who has added everything sends them
   * to create a toolkit they do not need.
   */
  const allEligibleAdded = useMemo(() => {
    let eligible = 0;
    for (const [, row] of projectToolkits.data ?? []) {
      if (SOURCE_TOOLKIT_TYPES.includes(row.type.toLowerCase())) eligible += 1;
    }
    return eligible > 0 && candidates.length === 0;
  }, [projectToolkits.data, candidates.length]);

  const saveSourceIds = useCallback(
    (sourceIds: readonly string[]) => {
      saveSources.mutate({ projectId, toolkitId, toolkit, settings: settingsValue, sourceIds });
    },
    [saveSources, projectId, toolkitId, toolkit, settingsValue],
  );

  return {
    ingestion,
    sources,
    summary,
    statusFailed: statusRead.isError,
    candidates,
    allEligibleAdded,
    saveSourceIds,
  };
}
