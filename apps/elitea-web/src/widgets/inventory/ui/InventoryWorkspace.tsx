/**
 * One Inventory toolkit's workspace: the graph canvas, the entity list,
 * sources, statistics, and the panel that asks questions about it.
 *
 * THE CANVAS IS BACK (#3972). The first port shipped none: "reproducing it
 * would mean shipping a graph-layout engine to render six nodes". That held
 * for the fixture and not for a real inventory, where one question touches
 * about 90 entities and 170 relations and a list cannot show how they
 * connect. So the Graph tab is a Cytoscape canvas (lazy-loaded: its chunk
 * is fetched only when the tab opens) over a BOUNDED subgraph — 500 nodes by
 * default, 2,000 at most — and the list it replaced is the Entities tab,
 * paged through the whole graph rather than capped at 200 rows.
 *
 * THE WORKSPACE OPENS ON GRAPH when the graph holds entities, and on Sources
 * when it holds none; a `tab` in the URL wins over both.
 *
 * THE VIEW IS THE URL'S (`lib/inventoryView.ts`): tab, search, facets, sort,
 * page, the open entity, and the graph's seed, depth and limit. The page owns
 * the router; this widget reads `search` and writes `onSearchChange`.
 *
 * THE SELECTION IS THE WIDGET'S, not a feature's. The list, the canvas, the
 * inspector and the ask panel's citations all move it, and
 * `no-sideways-features` forbids one feature reaching into another — so the
 * state that all of them share lives at the one place that composes them.
 */
import { useCallback, useMemo, useRef, useState } from 'react';

import Box from '@mui/material/Box';
import useMediaQuery from '@mui/material/useMediaQuery';
import type { SxProps, Theme } from '@mui/material/styles';

import { useQueryClient } from '@tanstack/react-query';

import { inventoryToolkitToolsKey, type InventorySettings, type InventoryTarget } from '@/entities/inventory';
import { useEntityDetail, useGraphBrowser, useGraphFacets } from '@/features/inventory-browser';
import { useInventoryAsk } from '@/features/inventory-chat';
import { useGraphExplorer } from '@/features/inventory-graph';
import { InventoryStatsPanel, useInventoryStats, useMaintenance } from '@/features/inventory-stats';
import { t } from '@/shared/i18n';

import { toolkitDescription } from '../lib/headerSummary';
import { openingTab, parseView, type InventorySearch, type InventorySearchPatch } from '../lib/inventoryView';
import { workspaceActions } from '../lib/workspaceActions';
import { useAnswerToGraph } from '../model/useAnswerToGraph';
import { useWorkspaceSources } from '../model/useWorkspaceSources';
import { EntityDetailPane } from './EntityDetailPane';
import { ASK_DOCK_WIDTH, InventoryAskDock } from './InventoryAskDock';
import { InventoryEntitiesTab } from './InventoryEntitiesTab';
import { InventoryGraphTab } from './InventoryGraphTab';
import { InventoryHeader } from './InventoryHeader';
import { InventorySourcesTab } from './InventorySourcesTab';
import { WorkspaceSearch } from './WorkspaceSearch';
import { WorkspaceTabBar } from './WorkspaceTabBar';

/**
 * The app's page recipe (pages/toolkits/Toolkits.tsx): the screen owns its
 * height, its tab bar and its scroll container, because the shell's `<main>`
 * supplies none of them and native scrollbars are hidden app-wide — a panel
 * without `overflowY: 'auto'` here could not be scrolled at all.
 */
const pageSx: SxProps<Theme> = { height: '100%', display: 'flex', flexDirection: 'column' };
/** The page beside the docked Ask panel: the panel's width kept clear. */
const pageBesideAskSx: SxProps<Theme> = { ...pageSx, pr: ASK_DOCK_WIDTH };
const tabPanelSx: SxProps<Theme> = { flex: 1, minHeight: 0, overflowY: 'auto', p: 3 };

export interface InventoryWorkspaceProps {
  readonly projectId: string;
  readonly toolkitId: string;
  /** The toolkit's name, shown above the tabs (the id when the row has none). */
  readonly name: string;
  readonly settings: InventorySettings;
  /**
   * The toolkit row as last read. Saving a source list is a PUT that REPLACES
   * the resource, so the request has to carry every field the row already had.
   */
  readonly toolkit: Readonly<Record<string, unknown>>;
  /** The URL's view keys (`lib/inventoryView.ts`). */
  readonly search: InventorySearch;
  /** Write view keys to the URL: a push, or a replace for a selection. */
  readonly onSearchChange: (patch: InventorySearchPatch, options: { readonly replace: boolean }) => void;
  /** The model Ask answers with; '' for the toolkit's own (#3971). */
  readonly askModel: string;
  /** The model picker, composed by the page (this widget may not import another widget). */
  readonly askModelPicker?: React.ReactNode;
}

export function InventoryWorkspace({
  projectId,
  toolkitId,
  name,
  settings,
  toolkit,
  search,
  onSearchChange,
  askModel,
  askModelPicker,
}: InventoryWorkspaceProps): React.JSX.Element {
  const target = useMemo<InventoryTarget>(() => ({ projectId, toolkitId, settings }), [projectId, toolkitId, settings]);
  const queryClient = useQueryClient();
  const view = useMemo(() => parseView(search), [search]);
  const docked = useMediaQuery((theme: Theme) => theme.breakpoints.up('lg'));
  const phone = useMediaQuery((theme: Theme) => theme.breakpoints.down('md'));
  const [askOpen, setAskOpen] = useState(false);
  const [phoneGraphShown, setPhoneGraphShown] = useState(false);
  const [prefill, setPrefill] = useState<{ readonly text: string; readonly nonce: number } | undefined>(undefined);
  const nonce = useRef(0);

  // `get_stats` is read on every tab: it decides the opening tab, and the
  // facets, the legend and the Statistics tab share its one cached answer.
  const facets = useGraphFacets(target);
  const tab = openingTab(view, facets);
  const selectedId = view.entity === '' ? null : view.entity;

  const invalidateGraph = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: inventoryToolkitToolsKey(target) });
  }, [queryClient, target]);
  const sources = useWorkspaceSources(target, toolkit, { open: tab === 'sources', onGraphChanged: invalidateGraph });

  const reads = tabReads(tab, { phone, graphShown: phoneGraphShown });
  const browser = useGraphBrowser(target, view.filter, view.paging, { enabled: reads.list });
  const detail = useEntityDetail(target, reads.detail ? selectedId : null);
  const stats = useInventoryStats(target, { enabled: tab === 'stats' });
  const maintenance = useMaintenance(target);
  const explorer = useGraphExplorer(
    target,
    { seed: view.seed, query: view.filter.query, depth: view.depth, limit: view.limit },
    { enabled: reads.canvas },
  );
  const ask = useInventoryAsk(target, { model: askModel });
  useAnswerToGraph(ask.answered, tab === 'graph' ? explorer.showEntities : null);

  const actions = workspaceActions({
    onSearchChange,
    explorer,
    browser,
    invalidateGraph,
    askAbout: (entityName) => {
      nonce.current += 1;
      setAskOpen(true);
      setPrefill({ text: askAboutText(entityName), nonce: nonce.current });
    },
  });

  const entitiesTab = (
    <InventoryEntitiesTab
      filter={view.filter}
      paging={view.paging}
      browser={browser}
      facets={facets}
      detail={detail}
      selectedId={selectedId}
      onFilter={actions.setFilter}
      onPaging={actions.setPaging}
      onSelect={actions.select}
      actions={actions.rowActions}
      onRestart={actions.restartList}
    />
  );

  return (
    <Box sx={askOpen && docked ? pageBesideAskSx : pageSx} data-testid="inventory-workspace" data-tab={tab ?? ''}>
      <InventoryHeader
        name={name}
        description={toolkitDescription(toolkit)}
        summary={sources.summary}
        statusFailed={sources.statusFailed}
        actions={<WorkspaceSearch query={view.filter.query} onSearch={actions.search} onRefresh={actions.refresh} />}
      />
      <WorkspaceTabBar
        tab={tab}
        onTab={actions.setTab}
        onOpenAsk={() => {
          setAskOpen(true);
        }}
      />

      <Box sx={tabPanelSx}>
        {tab === 'graph' ? (
          <InventoryGraphTab
            explorer={explorer}
            facets={facets}
            depth={view.depth}
            limit={view.limit}
            onBounds={actions.setBounds}
            selectedId={selectedId}
            actions={actions.canvas}
            details={<EntityDetailPane detail={detail} onOpen={actions.select} />}
            phoneList={entitiesTab}
            askOpen={askOpen && docked}
            exportName={name}
            phoneGraph={{
              shown: phoneGraphShown,
              onToggle: () => {
                setPhoneGraphShown((current) => !current);
              },
            }}
          />
        ) : null}

        {tab === 'entities' ? entitiesTab : null}

        {tab === 'sources' ? (
          <InventorySourcesTab
            target={target}
            toolkit={toolkit}
            sources={sources.sources}
            ingestion={sources.ingestion}
            candidates={sources.candidates}
            allEligibleAdded={sources.allEligibleAdded}
            onSaveSourceIds={sources.saveSourceIds}
          />
        ) : null}

        {tab === 'stats' ? (
          <InventoryStatsPanel
            stats={stats.stats}
            cachedGraphs={stats.cachedGraphs}
            cacheSizeBytes={stats.cacheSizeBytes}
            isPending={stats.isPending}
            error={stats.error}
            maintenanceRunning={maintenance.running}
            maintenanceMessage={maintenance.message}
            maintenanceError={maintenance.error}
            onRunMaintenance={maintenance.run}
          />
        ) : null}
      </Box>

      <InventoryAskDock
        target={target}
        ask={ask}
        open={askOpen}
        docked={docked}
        onClose={() => {
          setAskOpen(false);
        }}
        modelPicker={askModelPicker}
        prefill={prefill}
        onOpenEntity={(entityId) => {
          actions.openCited(entityId, tab);
        }}
      />
    </Box>
  );
}

/**
 * Which reads a tab needs: the entity list (the Entities tab, and the Graph
 * tab on a phone, which shows the list first), the open entity's detail, and
 * the graph walk. A phone's Graph tab shows the entity list until "Show
 * graph" (`phoneList`), so it reads the list, and the graph only once the
 * canvas is shown — a walk of up to 2,000 nodes nobody sees is not read.
 */
function tabReads(
  tab: string | null,
  screen: { readonly phone: boolean; readonly graphShown: boolean },
): { readonly list: boolean; readonly detail: boolean; readonly canvas: boolean } {
  const phoneList = screen.phone && !screen.graphShown;
  const browsing = tab === 'graph' || tab === 'entities';
  return {
    list: tab === 'entities' || (tab === 'graph' && phoneList),
    detail: browsing,
    canvas: tab === 'graph' && !phoneList,
  };
}

/** The question "Ask about this" starts with. */
function askAboutText(entityName: string): string {
  return t('inventory.ask.aboutEntity', 'What is {{name}}, and what does it connect to?', { name: entityName });
}
