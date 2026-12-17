/**
 * The graph canvas: a thin owner of one Cytoscape instance (#3972).
 *
 * IT OWNS THE INSTANCE'S LIFE: created when the element mounts (after the
 * library's chunk loads), destroyed when it unmounts. React renders NOTHING
 * inside the Cytoscape container — Cytoscape writes its own canvases there,
 * and a React child would be wiped or would fight it — so the overlays are
 * siblings.
 *
 * WHAT IS DRAWN IS `lib/cyBridge.ts`'s: the elements, the classes, the
 * layouts. This file only wires them to React's lifecycle and to the events.
 *
 * KEYBOARD AND SCREEN READERS: the container is an `application` with a name
 * and a description (the status line). `+`, `-` and `0` zoom and fit. The
 * keyboard twin of the canvas — selecting and expanding nodes — is the Nodes
 * list in the inspector, and the canvas mirrors its selection.
 */
import { useCallback, useEffect, useImperativeHandle, useRef, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import useMediaQuery from '@mui/material/useMediaQuery';
import type { SxProps, Theme } from '@mui/material/styles';
import type { Core, EventObject, LayoutOptions, SingularElementArgument } from 'cytoscape';

import { t } from '@/shared/i18n';
import { BannerMessage } from '@/shared/ui/BannerMessage';

import {
  applyState,
  applyStyle,
  layoutOptions,
  runLayout,
  syncElements,
  updateEdgeLabels,
  type GraphLayoutName,
} from '../lib/cyBridge';
import type { ExploredGraph } from '../lib/exploredGraph';
import { graphStylesheet } from '../lib/graphStyle';
import { loadCytoscape } from '../lib/loadCytoscape';
import type { GraphFocus } from '../model/useGraphExplorer';
import { useGraphTokens } from '../model/useGraphTokens';

const wrapSx: SxProps<Theme> = { position: 'relative', flex: 1, minHeight: 0, minWidth: 0 };
const containerSx: SxProps<Theme> = (theme) => ({
  position: 'absolute',
  inset: 0,
  '&:focus-visible': { outline: `2px solid ${theme.vars.palette.focus.ring}`, outlineOffset: -2 },
});
const overlaySx: SxProps<Theme> = (theme) => ({
  position: 'absolute',
  inset: 0,
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'center',
  pointerEvents: 'none',
  color: theme.vars.palette.role.textMuted,
});

const REDUCED_MOTION = '(prefers-reduced-motion: reduce)';
const ZOOM_STEP = 1.25;

/** What the toolbar and the inspector can do to the canvas. */
export interface GraphCanvasHandle {
  readonly fit: () => void;
  readonly zoomIn: () => void;
  readonly zoomOut: () => void;
  readonly relayout: () => void;
  readonly center: (id: string) => void;
  /** The whole graph as a PNG, or null before the canvas is ready. */
  readonly exportPng: () => Blob | null;
}

export interface GraphCanvasProps {
  readonly graph: ExploredGraph;
  /** The layers in colour order (`rankLayers`): the first ones take the palette. */
  readonly layerOrder: readonly string[];
  readonly selectedId: string | null;
  readonly layout: GraphLayoutName;
  readonly focus: GraphFocus | null;
  /** The id of the element that describes the canvas (the status line). */
  readonly describedBy: string;
  readonly onSelect: (id: string | null) => void;
  readonly onExpand: (id: string) => void;
  /** Right-click or long-press on a node, at viewport coordinates. */
  readonly onContextMenu: (id: string, x: number, y: number) => void;
  readonly ref?: React.Ref<GraphCanvasHandle>;
}

/** The callbacks the Cytoscape events call, read through a ref so the events bind once. */
interface Handlers {
  readonly onSelect: (id: string | null) => void;
  readonly onExpand: (id: string) => void;
  readonly onContextMenu: (id: string, x: number, y: number) => void;
}

/** The id of the element an event is on: Cytoscape types `target` as any. */
function targetId(event: EventObject): string {
  return (event.target as SingularElementArgument).id();
}

function bindEvents(cy: Core, handlers: { readonly current: Handlers }): void {
  cy.on('tap', 'node', (event) => {
    handlers.current.onSelect(targetId(event));
  });
  cy.on('tap', (event) => {
    if ((event.target as unknown) === cy) handlers.current.onSelect(null);
  });
  cy.on('dbltap', 'node', (event) => {
    handlers.current.onExpand(targetId(event));
  });
  const menu = (event: EventObject) => {
    const position = event.renderedPosition;
    const box = cy.container()?.getBoundingClientRect();
    handlers.current.onContextMenu(targetId(event), (box?.left ?? 0) + position.x, (box?.top ?? 0) + position.y);
  };
  cy.on('cxttap', 'node', menu);
  cy.on('taphold', 'node', menu);
  cy.on('zoom', () => {
    updateEdgeLabels(cy);
  });
  cy.on('mouseover', 'edge', (event) => {
    (event.target as SingularElementArgument).addClass('labelled');
  });
  cy.on('mouseout', 'edge', () => {
    updateEdgeLabels(cy);
  });
}

export function GraphCanvas({
  graph,
  layerOrder,
  selectedId,
  layout,
  focus,
  describedBy,
  onSelect,
  onExpand,
  onContextMenu,
  ref,
}: GraphCanvasProps): React.JSX.Element {
  const [element, setElement] = useState<HTMLDivElement | null>(null);
  const [cy, setCy] = useState<Core | null>(null);
  const [loadFailed, setLoadFailed] = useState(false);
  const [laying, setLaying] = useState(false);
  const reducedMotion = useMediaQuery(REDUCED_MOTION);
  const tokens = useGraphTokens(element);
  const handlers = useRef<Handlers>({ onSelect, onExpand, onContextMenu });
  handlers.current = { onSelect, onExpand, onContextMenu };
  const focusRef = useRef(focus);
  focusRef.current = focus;
  const layoutRef = useRef<GraphLayoutName | null>(null);
  // The layout running now, if any. ONE at a time: a new layout cancels the
  // last, and only a layout's own end clears the overlay — a graph change
  // that adds no node (a highlight fading, a node hidden) leaves a running
  // layout alone, so the overlay cannot be left up by a cancelled run.
  const layoutRun = useRef<{ cancel: () => void } | null>(null);
  const startLayout = useCallback((instance: Core, options: LayoutOptions, after?: () => void) => {
    layoutRun.current?.cancel();
    setLaying(true);
    // The handle exists, and is current, BEFORE the layout runs: a layout
    // that is not animated ends inside `runLayout` (Cytoscape fires
    // `layoutstop` from `run()`), so the end callback must find it there.
    const run: { cancel: () => void } = { cancel: () => undefined };
    layoutRun.current = run;
    run.cancel = runLayout(instance, options, () => {
      if (layoutRun.current === run) layoutRun.current = null;
      setLaying(false);
      after?.();
    });
  }, []);

  // Create on mount, destroy on unmount.
  useEffect(() => {
    if (element === null) return undefined;
    let instance: Core | null = null;
    let cancelled = false;
    loadCytoscape()
      .then((factory) => {
        if (cancelled) return;
        instance = factory({ container: element, elements: [], minZoom: 0.1, maxZoom: 4, boxSelectionEnabled: false });
        bindEvents(instance, handlers);
        setCy(instance);
      })
      .catch(() => {
        if (!cancelled) setLoadFailed(true);
      });
    return () => {
      cancelled = true;
      // A running layout (or its fallback timer) must not touch a destroyed instance.
      layoutRun.current?.cancel();
      layoutRun.current = null;
      instance?.destroy();
      setCy(null);
    };
  }, [element]);

  // Draw what the graph holds; lay it out when it gained nodes or the layout changed.
  useEffect(() => {
    if (cy === null) return;
    const added = syncElements(cy, graph);
    const layoutChanged = layoutRef.current !== layout;
    layoutRef.current = layout;
    if (added === 0 && !layoutChanged) return;
    const fresh = added === cy.nodes().length;
    startLayout(cy, layoutOptions(layout, !reducedMotion && !fresh, fresh), () => {
      updateEdgeLabels(cy);
      const ids = focusRef.current?.ids ?? [];
      const target = cy.nodes().filter((node) => ids.includes(node.id()));
      if (!fresh && target.nonempty()) {
        if (reducedMotion) cy.fit(target, 48);
        else cy.animate({ fit: { eles: target, padding: 48 } }, { duration: 300 });
      }
    });
  }, [cy, graph, layout, reducedMotion, startLayout]);

  // Colours, selection and highlight.
  useEffect(() => {
    if (cy === null) return;
    if (tokens !== null) applyStyle(cy, graphStylesheet(tokens, layerOrder));
    applyState(cy, selectedId, graph.highlighted);
  }, [cy, tokens, layerOrder, selectedId, graph.highlighted]);

  useImperativeHandle(
    ref,
    () => ({
      fit: () => cy?.fit(undefined, 24),
      zoomIn: () => cy?.zoom({ level: cy.zoom() * ZOOM_STEP, renderedPosition: center(cy) }),
      zoomOut: () => cy?.zoom({ level: cy.zoom() / ZOOM_STEP, renderedPosition: center(cy) }),
      relayout: () => {
        if (cy !== null) startLayout(cy, layoutOptions(layout, !reducedMotion, false));
      },
      center: (id: string) => {
        const node = cy?.getElementById(id);
        if (cy === null || node === undefined || node.empty()) return;
        if (reducedMotion) cy.center(node);
        else cy.animate({ center: { eles: node } }, { duration: 250 });
      },
      exportPng: () => (cy === null ? null : cy.png({ output: 'blob', full: true, scale: 2, bg: tokens?.labelBackground ?? '' })),
    }),
    [cy, layout, reducedMotion, tokens, startLayout],
  );

  if (loadFailed) {
    return (
      <Box sx={wrapSx} data-testid="inventory-graph-canvas-failed">
        <BannerMessage
          variant="error"
          message={t('inventory.canvas.loadFailed', 'The graph canvas could not be loaded. Reload the page to try again.')}
        />
      </Box>
    );
  }

  return (
    <Box sx={wrapSx}>
      <Box
        ref={setElement}
        sx={containerSx}
        role="application"
        tabIndex={0}
        aria-label={t('inventory.canvas.label', 'Knowledge graph canvas')}
        aria-describedby={describedBy}
        aria-roledescription={t('inventory.canvas.roleDescription', 'graph')}
        data-testid="inventory-graph-canvas"
        data-ready={cy === null ? 'false' : 'true'}
        onKeyDown={(event) => {
          if (cy === null) return;
          if (event.key === '+' || event.key === '=') cy.zoom({ level: cy.zoom() * ZOOM_STEP, renderedPosition: center(cy) });
          else if (event.key === '-') cy.zoom({ level: cy.zoom() / ZOOM_STEP, renderedPosition: center(cy) });
          else if (event.key === '0') cy.fit(undefined, 24);
          else return;
          event.preventDefault();
        }}
      />
      {cy === null || laying ? (
        <Box sx={overlaySx} data-testid="inventory-graph-laying-out">
          <Typography variant="bodySmall">
            {cy === null
              ? t('inventory.canvas.loading', 'Loading the canvas…')
              : t('inventory.canvas.layingOut', 'Calculating layout…')}
          </Typography>
        </Box>
      ) : null}
    </Box>
  );
}

/** The viewport's centre, the point a toolbar zoom keeps still. */
function center(cy: Core): { x: number; y: number } {
  return { x: cy.width() / 2, y: cy.height() / 2 };
}
