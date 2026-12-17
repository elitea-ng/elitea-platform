/**
 * "Nodes in view" (#3972): the keyboard twin of the canvas.
 *
 * A canvas is pixels; a keyboard or screen-reader user cannot pick a node out
 * of it. This list holds the same nodes, sorted by name and filterable: one
 * button per node (Enter or Space selects it), the arrow keys, Home and End
 * move between them and select as they go, and Tab reaches the current row's
 * "Expand", which walks one hop from that node. The canvas mirrors the selection (and centres on it),
 * so the two stay one view.
 *
 * A LIST OF BUTTONS, NOT AN ARIA LISTBOX: native buttons carry the focus, the
 * activation keys and the screen-reader role themselves, so no element needs
 * a role the platform already has a tag for.
 */
import { useMemo, useState } from 'react';

import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import TextField from '@mui/material/TextField';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';
import UnfoldMoreIcon from '@mui/icons-material/UnfoldMore';

import type { InventoryEntity } from '@/entities/inventory';
import { t } from '@/shared/i18n';

import { layerIndex, shapeFamily } from '../lib/graphEncoding';
import { layerPaint, type GraphTokens } from '../lib/graphStyle';
import { useGraphTokens } from '../model/useGraphTokens';
import { ShapeGlyph } from './ShapeGlyph';

const listSx: SxProps<Theme> = { mt: 1, mb: 0, p: 0, listStyle: 'none', maxHeight: '100%', overflowY: 'auto' };
const rowSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 0.5 };
const nodeButtonSx = (selected: boolean): SxProps<Theme> => (theme) => ({
  display: 'flex',
  flex: 1,
  minWidth: 0,
  alignItems: 'center',
  gap: 1,
  px: 1,
  py: 0.5,
  border: 'none',
  font: 'inherit',
  color: 'inherit',
  textAlign: 'start',
  cursor: 'pointer',
  borderRadius: theme.vars.shape.radiusSm,
  backgroundColor: selected ? theme.vars.palette.role.selected : 'transparent',
  '&:hover': { backgroundColor: theme.vars.palette.role.hover },
  '&:focus-visible': { outline: `2px solid ${theme.vars.palette.focus.ring}` },
});
const metaSx: SxProps<Theme> = (theme) => ({ color: theme.vars.palette.role.textMuted });

export interface GraphNodeListProps {
  readonly nodes: readonly InventoryEntity[];
  /** The layers in colour order (`rankLayers`): each glyph is its node's canvas colour. */
  readonly layerOrder: readonly string[];
  readonly selectedId: string | null;
  readonly onSelect: (id: string) => void;
  readonly onExpand: (id: string) => void;
}

/** The node the key moves to, or null when the key does not move. */
export function nextNode(
  nodes: readonly InventoryEntity[],
  selectedId: string | null,
  key: string,
): InventoryEntity | null {
  if (nodes.length === 0) return null;
  const index = nodes.findIndex((node) => node.id === selectedId);
  if (key === 'ArrowDown') return nodes[Math.min(nodes.length - 1, index + 1)] ?? null;
  if (key === 'ArrowUp') return nodes[Math.max(0, index - 1)] ?? null;
  if (key === 'Home') return nodes[0] ?? null;
  if (key === 'End') return nodes.at(-1) ?? null;
  return null;
}

/** Move focus to the row button the key points at, and select its node. */
function moveFocus(
  event: React.KeyboardEvent<HTMLElement>,
  visible: readonly InventoryEntity[],
  onSelect: (id: string) => void,
): void {
  const focused = (event.target as HTMLElement).closest('[data-node-id]')?.getAttribute('data-node-id') ?? null;
  const next = nextNode(visible, focused, event.key);
  if (next === null) return;
  event.preventDefault();
  onSelect(next.id);
  const buttons = event.currentTarget.querySelectorAll<HTMLElement>('[data-node-id]');
  buttons.forEach((button) => {
    if (button.dataset['nodeId'] === next.id) button.focus();
  });
}

/** A node's shape in its canvas colour: the layer's fill, or hollow for "other". */
function NodeGlyph({
  node,
  layerOrder,
  tokens,
}: {
  readonly node: InventoryEntity;
  readonly layerOrder: readonly string[];
  readonly tokens: GraphTokens | null;
}): React.JSX.Element {
  const shape = shapeFamily(node.type).shape;
  if (tokens === null) return <ShapeGlyph shape={shape} color="currentColor" />;
  const paint = layerPaint(tokens, layerIndex(layerOrder, node.layer));
  return <ShapeGlyph shape={shape} color={paint.fill} outline={paint.outline} />;
}

export function GraphNodeList({ nodes, layerOrder, selectedId, onSelect, onExpand }: GraphNodeListProps): React.JSX.Element {
  const [filter, setFilter] = useState('');
  // The canvas's resolved colours, so a glyph and its node are one colour.
  const [element, setElement] = useState<HTMLElement | null>(null);
  const tokens = useGraphTokens(element);
  const visible = useMemo(() => {
    const needle = filter.trim().toLowerCase();
    return [...nodes]
      .filter((node) => needle === '' || `${node.name} ${node.type} ${node.layer}`.toLowerCase().includes(needle))
      .sort((left, right) => left.name.localeCompare(right.name) || left.id.localeCompare(right.id));
  }, [nodes, filter]);
  // One tab stop for the whole list: the selected row, else the first.
  const tabStop = visible.some((node) => node.id === selectedId) ? selectedId : (visible[0]?.id ?? null);
  const expandLabel = t('inventory.nodes.expand', 'Expand one hop');

  return (
    <Box ref={setElement} data-testid="inventory-graph-nodes">
      <TextField
        size="small"
        fullWidth
        value={filter}
        label={t('inventory.nodes.filter', 'Filter nodes')}
        slotProps={{ htmlInput: { 'data-testid': 'inventory-graph-nodes-filter' } }}
        onChange={(event) => {
          setFilter(event.target.value);
        }}
      />
      {visible.length === 0 ? (
        <Typography variant="bodySmall" sx={metaSx} data-testid="inventory-graph-nodes-empty">
          {t('inventory.nodes.empty', 'No nodes in view.')}
        </Typography>
      ) : (
        <Box
          component="ul"
          sx={listSx}
          aria-label={t('inventory.nodes.label', 'Nodes in view')}
          data-testid="inventory-graph-nodes-list"
          onKeyDown={(event) => {
            moveFocus(event, visible, onSelect);
          }}
        >
          {visible.map((node) => (
            <Box component="li" key={node.id} sx={rowSx} data-testid="inventory-graph-node" data-entity-id={node.id}>
              <Box
                component="button"
                type="button"
                data-node-id={node.id}
                tabIndex={node.id === tabStop ? 0 : -1}
                aria-pressed={node.id === selectedId}
                sx={nodeButtonSx(node.id === selectedId)}
                onClick={() => {
                  onSelect(node.id);
                }}
              >
                <NodeGlyph node={node} layerOrder={layerOrder} tokens={tokens} />
                <Box component="span">
                  <Typography component="span" variant="bodySmall" sx={{ display: 'block' }}>
                    {node.name}
                  </Typography>
                  <Typography component="span" variant="labelSmall" sx={metaSx}>
                    {[node.type, node.layer].filter((part) => part !== '').join(' · ')}
                  </Typography>
                </Box>
              </Box>
              <Tooltip title={expandLabel}>
                <IconButton
                  size="small"
                  // The current row's Expand is the next tab stop after it.
                  tabIndex={node.id === tabStop ? 0 : -1}
                  aria-label={`${expandLabel}: ${node.name}`}
                  data-testid="inventory-graph-node-expand"
                  onClick={() => {
                    onExpand(node.id);
                  }}
                >
                  <UnfoldMoreIcon fontSize="small" />
                </IconButton>
              </Tooltip>
            </Box>
          ))}
        </Box>
      )}
    </Box>
  );
}
