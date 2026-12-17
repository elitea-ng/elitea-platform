/**
 * The canvas and everything over it (#3972): the toolbar, the legend, the
 * notices, the canvas itself, the status line and the node menu.
 *
 * The canvas is drawn by `features/inventory-graph`; this is where its
 * events meet the workspace — a node click is the workspace's selection, a
 * menu's "Ask about this" fills the Ask panel, "Open in list" switches tab.
 */
import { useId, useRef, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { InventoryCount } from '@/entities/inventory';
import {
  GraphCanvas,
  GraphContextMenu,
  GraphLegend,
  GraphStatusLine,
  GraphToolbar,
  type GraphCanvasHandle,
  type GraphExplorer,
  type GraphLayoutName,
  type GraphMenuAnchor,
} from '@/features/inventory-graph';
import { t } from '@/shared/i18n';
import { triggerBlobDownload } from '@/shared/lib/download';
import { BannerMessage } from '@/shared/ui/BannerMessage';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { useCentreOnSelection } from '../model/useCentreOnSelection';

const areaSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1, flex: 1, minWidth: 0, minHeight: 0 };
const topSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', alignItems: 'flex-start', justifyContent: 'space-between', gap: 1 };
const canvasBoxSx: SxProps<Theme> = (theme) => ({
  position: 'relative',
  display: 'flex',
  flex: 1,
  minHeight: theme.spacing(40),
  borderRadius: theme.vars.shape.radiusSm,
  border: `1px solid ${theme.vars.palette.divider}`,
  backgroundColor: theme.vars.palette.role.bg,
});
const emptySx: SxProps<Theme> = (theme) => ({
  position: 'absolute',
  inset: 0,
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'center',
  p: 3,
  textAlign: 'center',
  color: theme.vars.palette.role.textMuted,
  pointerEvents: 'none',
});
const noticeSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1 };

/** What the canvas area asks of the workspace. */
export interface CanvasAreaActions {
  readonly onSelect: (id: string | null) => void;
  readonly onAsk: (id: string) => void;
  readonly onOpenInList: (id: string) => void;
}

export interface GraphCanvasAreaProps {
  readonly explorer: GraphExplorer;
  readonly depth: number;
  readonly limit: number;
  readonly selectedId: string | null;
  readonly layers: readonly InventoryCount[];
  /** The layers in colour order (`rankLayers`). */
  readonly layerOrder: readonly string[];
  readonly types: readonly InventoryCount[];
  readonly actions: CanvasAreaActions;
  /** The file name stem of an exported picture. */
  readonly exportName: string;
}

export function GraphCanvasArea({
  explorer,
  depth,
  limit,
  selectedId,
  layers,
  layerOrder,
  types,
  actions,
  exportName,
}: GraphCanvasAreaProps): React.JSX.Element {
  const canvas = useRef<GraphCanvasHandle>(null);
  const statusId = useId();
  const [layout, setLayout] = useState<GraphLayoutName>('fcose');
  const [menu, setMenu] = useState<GraphMenuAnchor | null>(null);
  const { graph } = explorer;

  // A selection made elsewhere comes into view; one made on the canvas does not move it.
  const selectOnCanvas = useCentreOnSelection(
    selectedId,
    (id) => canvas.current?.center(id),
    actions.onSelect,
  );

  return (
    <Box sx={areaSx}>
      <Box sx={topSx}>
        <GraphToolbar
          layout={layout}
          onLayout={setLayout}
          disabled={graph.nodes.length === 0}
          actions={{
            onZoomIn: () => canvas.current?.zoomIn(),
            onZoomOut: () => canvas.current?.zoomOut(),
            onFit: () => canvas.current?.fit(),
            onRelayout: () => canvas.current?.relayout(),
            onClear: explorer.clear,
            onExport: () => {
              const blob = canvas.current?.exportPng();
              if (blob !== null && blob !== undefined) triggerBlobDownload(blob, `${exportName}-graph.png`);
            },
          }}
        />
        <GraphLegend layers={layers} layerOrder={layerOrder} types={types} />
      </Box>
      {explorer.error === null ? null : <BannerMessage variant="error" message={explorer.error} />}
      {graph.revisionChanged ? (
        <Box sx={noticeSx} data-testid="inventory-canvas-updated">
          <BannerMessage
            variant="info"
            message={t('inventory.canvas.updated', 'Graph updated: the canvas mixes two versions of the graph.')}
          />
          <BaseBtn variant="secondary" size="small" data-testid="inventory-canvas-updated-refresh" onClick={explorer.refresh}>
            {t('inventory.entities.refresh', 'Refresh')}
          </BaseBtn>
        </Box>
      ) : null}
      <Box sx={canvasBoxSx}>
        <GraphCanvas
          ref={canvas}
          graph={graph}
          layerOrder={layerOrder}
          selectedId={selectedId}
          layout={layout}
          focus={explorer.focus}
          describedBy={statusId}
          onSelect={selectOnCanvas}
          // A double-click expands by the Filters tab's depth.
          onExpand={(id) => {
            explorer.expand(id, depth);
          }}
          onContextMenu={(id, x, y) => {
            setMenu({ id, x, y });
          }}
        />
        {graph.nodes.length === 0 && !explorer.pending ? (
          <Box sx={emptySx} data-testid="inventory-canvas-empty">
            <Typography variant="bodyMedium">
              {t('inventory.canvas.empty', 'Nothing on the canvas. Search, or open an entity in the graph.')}
            </Typography>
          </Box>
        ) : null}
      </Box>
      <GraphStatusLine id={statusId} graph={graph} limit={limit} lastMs={explorer.lastMs} pending={explorer.pending} />
      <GraphContextMenu
        anchor={menu}
        onClose={() => {
          setMenu(null);
        }}
        actions={{
          onExpand: (id, hops) => {
            explorer.expand(id, hops);
          },
          onHide: explorer.hide,
          onAsk: actions.onAsk,
          onOpenInList: actions.onOpenInList,
        }}
      />
    </Box>
  );
}
