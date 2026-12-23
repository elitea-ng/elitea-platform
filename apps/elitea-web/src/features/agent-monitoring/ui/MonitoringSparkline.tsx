/**
 * The last scores of one agent as a small line, oldest first. The line shows
 * the direction, not the level (the score stands beside it), so it is drawn
 * over the agent's own range, and over at least MIN_SPAN points: a change of a
 * point or two stays nearly flat. The same numbers are the text a screen
 * reader gets.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import type { MonitoringTrendPoint } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { visuallyHidden } from '@/shared/lib/visuallyHidden';

const WIDTH = 72;
const HEIGHT = 24;
const INSET = 3;
const MIN_SPAN = 20;

function place(points: readonly MonitoringTrendPoint[]): readonly { readonly x: number; readonly y: number }[] {
  const step = (WIDTH - 2 * INSET) / Math.max(points.length - 1, 1);
  const scores = points.map((point) => point.score);
  const middle = (Math.min(...scores) + Math.max(...scores)) / 2;
  const span = Math.max(Math.max(...scores) - Math.min(...scores), MIN_SPAN);
  return points.map((point, index) => ({
    x: INSET + index * step,
    y: HEIGHT / 2 - ((point.score - middle) / span) * (HEIGHT - 2 * INSET),
  }));
}

export function MonitoringSparkline({ points, 'data-testid': testId }: { readonly points: readonly MonitoringTrendPoint[]; readonly 'data-testid': string }): ReactNode {
  const placed = place(points);
  const last = placed.at(-1);
  if (last === undefined) return null;
  return (
    <Box sx={lineSx}>
      <svg viewBox={`0 0 ${WIDTH} ${HEIGHT}`} width={WIDTH} height={HEIGHT} aria-hidden="true">
        <polyline points={placed.map(({ x, y }) => `${x},${y}`).join(' ')} fill="none" stroke="currentColor" strokeWidth="2" strokeLinejoin="round" />
        <circle cx={last.x} cy={last.y} r="2.5" fill="currentColor" />
      </svg>
      <Box component="span" sx={visuallyHidden} data-testid={testId}>
        {t('features.agentMonitoring.row.trend', 'Last scores, oldest first: {{scores}}', {
          scores: points.map((point) => Math.round(point.score)).join(', '),
        })}
      </Box>
    </Box>
  );
}

const lineSx: SxProps<Theme> = { color: 'role.textMuted', display: 'inline-flex', position: 'relative' };
