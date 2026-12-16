/**
 * The Sources tab: the table, and the three dialogs it opens.
 *
 * "RUN INGESTION" ASKS FOR THE ESTIMATE FIRST (issue 3889). The click opens
 * the estimate dialog, which shows what the run would read before anything
 * reads it; the run starts only from there. A run the user confirmed with the
 * numbers on screen carries `confirm`, so the engine does not estimate again.
 *
 * THE SCOPE IS EDITED HERE TOO: the branch and the include and exclude
 * patterns of a source, saved into the toolkit's `source_configs` with the
 * same PUT that saves the source list.
 */
import { useMemo, useState } from 'react';

import Box from '@mui/material/Box';

import { inventoryConfig, type InventoryTarget } from '@/entities/inventory';
import {
  AddSourceDialog,
  IngestionEstimateDialog,
  InventorySourcesPanel,
  SourceScopeDialog,
  storedScope,
  useIngestionEstimate,
  useSaveSourceScope,
  type IngestionRun,
  type InventorySourcesView,
  type SourceCandidate,
} from '@/features/inventory-sources';

import { IngestionBanner } from './IngestionBanner';

export interface InventorySourcesTabProps {
  readonly target: InventoryTarget;
  /** The toolkit row as last read: a save is a PUT of the whole row. */
  readonly toolkit: Readonly<Record<string, unknown>>;
  readonly sources: InventorySourcesView;
  readonly ingestion: IngestionRun;
  readonly candidates: readonly SourceCandidate[];
  readonly allEligibleAdded: boolean;
  /** Saves a new source list. */
  readonly onSaveSourceIds: (sourceIds: readonly string[]) => void;
}

export function InventorySourcesTab({
  target,
  toolkit,
  sources,
  ingestion,
  candidates,
  allEligibleAdded,
  onSaveSourceIds,
}: InventorySourcesTabProps): React.JSX.Element {
  const [addSourceOpen, setAddSourceOpen] = useState(false);
  const [scopeSourceId, setScopeSourceId] = useState<string | null>(null);
  const estimate = useIngestionEstimate(target);
  const saveScope = useSaveSourceScope();
  const configuredSourceIds = useMemo(() => inventoryConfig.sourceIds(target.settings), [target.settings]);

  // The id stands in for a source the list no longer holds (a refresh
  // removed it while its dialog was open).
  const nameOf = (sourceId: string): string =>
    sources.sources.find((source) => source.toolkitId === sourceId)?.name ?? sourceId;
  const estimateSourceId = estimate.sourceId;

  const closeScope = () => {
    setScopeSourceId(null);
    saveScope.reset();
  };

  return (
    <Box>
      <IngestionBanner run={ingestion} />
      <InventorySourcesPanel
        sources={sources.sources}
        ingestion={sources.ingestion}
        isPending={sources.isPending}
        statusError={sources.statusError}
        runningSourceId={ingestion.runningSourceId}
        canIngest={inventoryConfig.llmModel(target.settings) !== ''}
        onIngest={estimate.request}
        onStop={(invocationId) => {
          if (invocationId === null) ingestion.stop();
          else ingestion.stopRunning(invocationId);
        }}
        onAddSource={() => {
          setAddSourceOpen(true);
        }}
        onRemoveSource={(sourceToolkitId) => {
          onSaveSourceIds(configuredSourceIds.filter((id) => id !== sourceToolkitId));
        }}
        onEditScope={setScopeSourceId}
      />
      <AddSourceDialog
        open={addSourceOpen}
        candidates={candidates}
        allAdded={allEligibleAdded}
        onAdd={(sourceToolkitId) => {
          setAddSourceOpen(false);
          onSaveSourceIds([...configuredSourceIds, sourceToolkitId]);
        }}
        onClose={() => {
          setAddSourceOpen(false);
        }}
      />
      {scopeSourceId === null ? null : (
        <SourceScopeDialog
          key={scopeSourceId}
          open
          sourceName={nameOf(scopeSourceId)}
          initial={storedScope(target.settings, scopeSourceId)}
          saving={saveScope.isPending}
          error={saveScope.error?.message ?? null}
          onSave={(scope) => {
            saveScope.mutate(
              {
                projectId: target.projectId,
                toolkitId: target.toolkitId,
                toolkit,
                settings: target.settings,
                sourceId: scopeSourceId,
                scope,
              },
              { onSuccess: closeScope },
            );
          }}
          onClose={closeScope}
        />
      )}
      {estimateSourceId === null ? null : (
        <IngestionEstimateDialog
          key={estimateSourceId}
          open
          sourceName={nameOf(estimateSourceId)}
          state={estimate}
          onRun={(confirmed) => {
            estimate.clear();
            ingestion.start(estimateSourceId, false, confirmed);
          }}
          onClose={estimate.clear}
        />
      )}
    </Box>
  );
}
