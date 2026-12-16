/**
 * Public API — spec §3.3: named exports only, curated (§3.5 budget: ≤20).
 *
 * The widget starts a run and renders the panel; nothing else is public.
 * `statusForSource` and `sourceStatusView` are the two pieces of decidable
 * logic in the slice and they stay internal — their tests live here, and a
 * second caller matching sources by its own rule is how two screens come to
 * disagree about whether a source has ever been ingested.
 *
 * The scope editor and the estimate before a run (issue 3889) are composed by
 * the widget too: `storedScope` gives the editor its starting draft.
 */
export { useInventorySources, type InventorySourcesView } from './model/useInventorySources';
export { useIngestionRun, type IngestionRun } from './model/useIngestionRun';
export { useIngestionEstimate } from './model/useIngestionEstimate';
export { InventorySourcesPanel } from './ui/InventorySourcesPanel';
export { AddSourceDialog, type SourceCandidate } from './ui/AddSourceDialog';
export { SourceScopeDialog } from './ui/SourceScopeDialog';
export { IngestionEstimateDialog } from './ui/IngestionEstimateDialog';
export { storedScope } from './lib/sourceScope';
export { sameRepositorySources } from './lib/sameRepository';
export { sourceStatusView } from './lib/sourceStatus';
export { SOURCE_TOOLKIT_TYPES, useSaveSources, useSaveSourceScope } from './api/inventorySourcesApi';
