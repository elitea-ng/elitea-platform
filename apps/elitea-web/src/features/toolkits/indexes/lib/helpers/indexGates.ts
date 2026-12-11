import { t } from '@/shared/i18n';

import { IndexStatuses, IndexesToolsEnum, RUNNABLE_INDEX_STATUSES } from '../constants/indexDetails.constants';
import { toDisplayString } from './displayString.local';

/**
 * The two gates of an index's affordances, ported from v1's
 * `indexSearchBlockedReason` / `indexBuildBlockedReason`
 * (`frontends/EliteaUI`, `features/toolkits/indexes/lib/helpers/indexDetails.helpers.js`).
 * Each returns the tooltip of every control it disables, or `null`.
 */

const SEARCH_TOOLS: readonly string[] = [IndexesToolsEnum.searchIndexData, IndexesToolsEnum.stepbackSearchIndex, IndexesToolsEnum.stepbackSummaryIndex];

/** States in which a reindex has not replaced the previous data: running, failed or stopped. */
const RETAINING_STATES: readonly string[] = [IndexStatuses.progress, IndexStatuses.fail, IndexStatuses.cancelled];

/**
 * Whether the index still holds searchable data (issue 3562). The server's
 * `indexed_chunks` is the INDEX's total, kept across a run that fails or is
 * stopped (`indexregistry/transitions.go`), so it is the one field that
 * proves the store has rows. A remembered history entry is not: it stays over
 * an index that is empty.
 */
export function hasRetainedIndexData(metadata: Readonly<Record<string, unknown>> | undefined): boolean {
  return Number(metadata?.['indexed_chunks']) > 0;
}

/**
 * Why the index cannot be searched now. A reindex does not touch the previous
 * data until it succeeds, so a run in progress, failed or stopped over an index
 * that holds data leaves that data searchable (issue 3562).
 */
export function indexSearchBlockedReason(metadata: Readonly<Record<string, unknown>>, selectedIndexTools: readonly string[]): string | null {
  const state = toDisplayString(metadata['state']);
  const hasSearchTool = selectedIndexTools.some((tool) => SEARCH_TOOLS.includes(tool));
  const noSearchTool = t('features.toolkits.indexGates.noSearchTool', 'No search tools are selected in the toolkit');
  if (RETAINING_STATES.includes(state) && hasRetainedIndexData(metadata)) return hasSearchTool ? null : noSearchTool;
  if (state === IndexStatuses.progress) return t('features.toolkits.indexGates.inProgress', 'Unavailable while indexing is in progress');
  if (!RUNNABLE_INDEX_STATUSES.includes(state)) return t('features.toolkits.indexGates.notReady', 'The index has no data to search yet');
  return hasSearchTool ? null : noSearchTool;
}

/**
 * Why the index cannot be built or rebuilt (issue 3474). Reads the toolkit's
 * RAW `settings.selected_tools`, not the filtered index-tool list: an absent
 * or empty list is the unrestricted state (every toolkit exposes all its tools
 * then), which a filtered empty list cannot tell from "Index data turned off".
 * The server refuses the same start with a typed 400.
 */
export function indexBuildBlockedReason(toolkitValues: Readonly<Record<string, unknown>>): string | null {
  const settings = toolkitValues['settings'] as Readonly<Record<string, unknown>> | undefined;
  const raw = settings?.['selected_tools'];
  // Same reading as the server's `IndexDataToolSelected`: only string entries name a tool.
  const selected = Array.isArray(raw) ? (raw as readonly unknown[]).filter((tool): tool is string => typeof tool === 'string') : [];
  if (selected.length === 0 || selected.includes(IndexesToolsEnum.indexData)) return null;
  return t('features.toolkits.indexGates.indexDataDisabled', 'Enable the “Index data” tool to activate indexing');
}
