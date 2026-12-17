/**
 * The canvas's status line (#3972): "{n} nodes / {e} edges · Limit {limit} ·
 * {ms} ms", and the two warnings — the user's limit was reached, the server
 * cut its answer. A polite live region, and the canvas's description, so a
 * screen reader hears what the canvas holds after every change without
 * having to look at it.
 */
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import type { ExploredGraph } from '../lib/exploredGraph';

const outputSx: SxProps<Theme> = { display: 'block' };
const lineSx: SxProps<Theme> = (theme) => ({ color: theme.vars.palette.role.textMuted });
const warnSx: SxProps<Theme> = (theme) => ({ color: theme.vars.palette.role.warning });

export interface GraphStatusLineProps {
  readonly id: string;
  readonly graph: ExploredGraph;
  readonly limit: number;
  readonly lastMs: number | null;
  readonly pending: boolean;
}

export function GraphStatusLine({ id, graph, limit, lastMs, pending }: GraphStatusLineProps): React.JSX.Element {
  const parts = [
    t('inventory.canvas.counts', '{{nodes}} nodes / {{edges}} edges', {
      nodes: graph.nodes.length.toLocaleString(),
      edges: graph.edges.length.toLocaleString(),
    }),
    t('inventory.canvas.limit', 'Limit {{limit}}', { limit: limit.toLocaleString() }),
  ];
  if (lastMs !== null) parts.push(t('inventory.canvas.ms', '{{ms}} ms', { ms: lastMs.toLocaleString() }));
  if (graph.truncated) parts.push(t('inventory.canvas.truncated', 'truncated'));
  return (
    <Box component="output" id={id} aria-live="polite" sx={outputSx} data-testid="inventory-graph-status">
      <Typography variant="bodySmall" sx={lineSx} data-testid="inventory-graph-counts">
        {pending ? t('inventory.canvas.reading', 'Reading the graph…') : parts.join(' · ')}
      </Typography>
      {graph.limitReached ? (
        <Typography variant="bodySmall" sx={warnSx} data-testid="inventory-graph-limit-reached">
          {t('inventory.canvas.limitReached', 'Limit reached ({{limit}}). Raise the limit or clear.', {
            limit: limit.toLocaleString(),
          })}
        </Typography>
      ) : null}
    </Box>
  );
}
