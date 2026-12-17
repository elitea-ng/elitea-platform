/**
 * The Graph tab (#3972): the canvas, and the inspector beside it.
 *
 * THE LAYOUT FOLLOWS THE SCREEN:
 *
 *  - from `lg` up, the canvas takes the room and the inspector is a column
 *    beside it; with the Ask panel also open below about 1,280 px, the
 *    inspector folds to an icon rail;
 *  - on a tablet (`md`), the canvas is full width and the inspector opens as
 *    a drawer over it;
 *  - on a phone, the tab shows the entity list, with "Show graph" for the
 *    canvas, and the inspector opens as a bottom sheet.
 *
 * The SELECTION is the workspace's, not this tab's: the list, the canvas, the
 * inspector and the Ask citations all move one `selectedId`.
 */
import { useMemo, useState } from 'react';

import Box from '@mui/material/Box';
import Drawer from '@mui/material/Drawer';
import useMediaQuery from '@mui/material/useMediaQuery';
import type { SxProps, Theme } from '@mui/material/styles';

import type { GraphFacets } from '@/features/inventory-browser';
import { GraphFiltersPanel, GraphNodeList, rankLayers, type GraphExplorer } from '@/features/inventory-graph';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { GraphCanvasArea, type CanvasAreaActions } from './GraphCanvasArea';
import { GraphInspector, InspectorRail, type InspectorTab } from './GraphInspector';

const rowSx: SxProps<Theme> = { display: 'flex', gap: 2, height: '100%', minHeight: 0 };
const columnSx: SxProps<Theme> = (theme) => ({
  width: theme.spacing(40),
  flexShrink: 0,
  borderLeft: `1px solid ${theme.vars.palette.divider}`,
});
const drawerSx: SxProps<Theme> = (theme) => ({ width: theme.spacing(40), height: '100%' });
const sheetSx: SxProps<Theme> = { maxHeight: '70vh', height: '70vh' };
const switchSx: SxProps<Theme> = { display: 'flex', justifyContent: 'flex-end', gap: 1, mb: 1 };

/** The width below which a column inspector and an open Ask panel do not both fit. */
const BOTH_PANELS_MIN_PX = 1280;

export interface InventoryGraphTabProps {
  readonly explorer: GraphExplorer;
  readonly facets: GraphFacets;
  readonly depth: number;
  readonly limit: number;
  readonly onBounds: (bounds: { readonly depth: number; readonly limit: number }) => void;
  readonly selectedId: string | null;
  readonly actions: CanvasAreaActions;
  /** The selected entity's details (the inspector's first tab). */
  readonly details: React.ReactNode;
  /** The entity list a phone shows instead of the canvas. */
  readonly phoneList: React.ReactNode;
  readonly askOpen: boolean;
  readonly exportName: string;
  /**
   * On a phone, whether the canvas is shown instead of the list. The
   * workspace holds it: the graph is read only once the canvas is shown.
   */
  readonly phoneGraph: { readonly shown: boolean; readonly onToggle: () => void };
}

/**
 * The relation choices for the Filters tab: every relation the walks have
 * returned, and every relation ticked — never just the canvas's edges, which
 * shrink with the filter and would take away the other choices, or the
 * ticked one when the filtered walk found none.
 */
function relationTypes(explorer: GraphExplorer): readonly string[] {
  return [...new Set([...explorer.relations, ...explorer.scope.relations])].sort();
}

export function InventoryGraphTab(props: InventoryGraphTabProps): React.JSX.Element {
  const { explorer, facets, depth, limit, onBounds, selectedId, actions, details, phoneList, askOpen, exportName, phoneGraph } =
    props;
  const desktop = useMediaQuery((theme: Theme) => theme.breakpoints.up('lg'));
  const phone = useMediaQuery((theme: Theme) => theme.breakpoints.down('md'));
  const roomy = useMediaQuery((theme: Theme) => theme.breakpoints.up(BOTH_PANELS_MIN_PX));
  const [tab, setTab] = useState<InspectorTab>('details');
  const [inspectorOpen, setInspectorOpen] = useState(false);
  // The layers in colour order, the graph's own (#3972): one order for the
  // canvas, the legend and the Nodes list, so a colour means one layer.
  const nodes = explorer.graph.nodes;
  const layerOrder = useMemo(() => rankLayers(facets.layers, nodes.map((node) => node.layer)), [facets.layers, nodes]);

  const inspector = (
    <GraphInspector
      tab={tab}
      onTab={setTab}
      details={details}
      filters={
        <GraphFiltersPanel
          depth={depth}
          limit={limit}
          onBounds={onBounds}
          scope={explorer.scope}
          onScope={explorer.setScope}
          layers={facets.layers}
          types={facets.types}
          relations={relationTypes(explorer)}
          sources={facets.sources}
        />
      }
      nodes={
        <GraphNodeList
          nodes={nodes}
          layerOrder={layerOrder}
          selectedId={selectedId}
          onSelect={actions.onSelect}
          onExpand={(id) => {
            explorer.expand(id, depth);
          }}
        />
      }
    />
  );

  const canvasArea = (
    <GraphCanvasArea
      explorer={explorer}
      depth={depth}
      limit={limit}
      selectedId={selectedId}
      layers={facets.layers}
      layerOrder={layerOrder}
      types={facets.types}
      actions={actions}
      exportName={exportName}
    />
  );

  const openInspector = (next: InspectorTab) => {
    setTab(next);
    setInspectorOpen(true);
  };

  if (desktop) {
    const folded = askOpen && !roomy && !inspectorOpen;
    return (
      <Box sx={rowSx} data-testid="inventory-graph-tab" data-layout="desktop">
        {canvasArea}
        <Box sx={columnSx}>{folded ? <InspectorRail onOpen={openInspector} /> : inspector}</Box>
      </Box>
    );
  }

  const inspectorButton = (
    <BaseBtn
      variant="secondary"
      size="small"
      data-testid="inventory-graph-open-inspector"
      onClick={() => {
        setInspectorOpen(true);
      }}
    >
      {t('inventory.inspector.open', 'Details and filters')}
    </BaseBtn>
  );
  const closeInspector = () => {
    setInspectorOpen(false);
  };

  return (
    <Box data-testid="inventory-graph-tab" data-layout={phone ? 'phone' : 'tablet'}>
      <Box sx={switchSx}>
        {phone ? (
          <BaseBtn
            variant="secondary"
            size="small"
            aria-pressed={phoneGraph.shown}
            data-testid="inventory-graph-show-canvas"
            onClick={phoneGraph.onToggle}
          >
            {phoneGraph.shown ? t('inventory.graph.showList', 'Show list') : t('inventory.graph.showGraph', 'Show graph')}
          </BaseBtn>
        ) : null}
        {inspectorButton}
      </Box>
      {phone && !phoneGraph.shown ? phoneList : <Box sx={rowSx}>{canvasArea}</Box>}
      <Drawer
        anchor={phone ? 'bottom' : 'right'}
        open={inspectorOpen}
        onClose={closeInspector}
        slotProps={{ paper: { sx: phone ? sheetSx : drawerSx } }}
      >
        {inspector}
      </Drawer>
    </Box>
  );
}
