/**
 * The 24-hour sparkline of the Client health card (ADR-0058 E9.12, issue
 * 2704): one series, the reports of every client kind per hour, oldest
 * first. One series takes the first categorical slot of the overview's
 * palette (`./securityChartPalette.json`, validated on both surfaces) and
 * needs no legend; the heading states the total, a tooltip names each hour,
 * and the same numbers are a table for a screen reader.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import { useTheme } from '@mui/material/styles';
import { Area, AreaChart, ResponsiveContainer, Tooltip, XAxis } from 'recharts';

import { t } from '@/shared/i18n';
import { visuallyHidden } from '@/shared/lib/visuallyHidden';

import type { HourPoint } from './clientHealthModel';
import chartPalette from './securityChartPalette.json';

const HOUR = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' });

function hourLabel(start: number): string {
  return HOUR.format(new Date(start));
}

function SparklineTable({ points }: { readonly points: readonly HourPoint[] }): ReactNode {
  return (
    <Box component="table" sx={visuallyHidden} data-testid="client-health-sparkline-table">
      <caption>{t('pages.admin.securitySignals.clientHealth.sparkline.caption', 'Client error reports per hour')}</caption>
      <thead>
        <tr>
          <th scope="col">{t('pages.admin.securitySignals.chart.bucket', 'Hour')}</th>
          <th scope="col">{t('pages.admin.securitySignals.clientHealth.reports', 'Reports')}</th>
        </tr>
      </thead>
      <tbody>
        {points
          .filter((point) => point.reports > 0)
          .map((point) => (
            <tr key={point.start}>
              <th scope="row">{hourLabel(point.start)}</th>
              <td>{point.reports}</td>
            </tr>
          ))}
      </tbody>
    </Box>
  );
}

export function ClientHealthSparkline({ points }: { readonly points: readonly HourPoint[] }): ReactNode {
  const theme = useTheme();
  const stroke = chartPalette.slots[0] ?? theme.vars.palette.role.textMuted;
  const data = points.map((point) => ({ hour: hourLabel(point.start), reports: point.reports }));
  return (
    <Box data-testid="client-health-sparkline">
      <Box sx={{ width: '100%', height: '3rem' }} aria-hidden>
        <ResponsiveContainer width="100%" height="100%">
          <AreaChart data={data} margin={{ top: 4, right: 0, bottom: 0, left: 0 }}>
            <XAxis dataKey="hour" hide />
            <Tooltip
              cursor={{ stroke: theme.vars.palette.role.border }}
              contentStyle={{ background: theme.vars.palette.role.elevated, border: `1px solid ${theme.vars.palette.role.border}` }}
              labelStyle={{ color: theme.vars.palette.role.text }}
              itemStyle={{ color: theme.vars.palette.role.text }}
            />
            <Area
              type="monotone"
              dataKey="reports"
              name={t('pages.admin.securitySignals.clientHealth.reports', 'Reports')}
              stroke={stroke}
              strokeWidth={2}
              fill={stroke}
              fillOpacity={0.15}
              isAnimationActive={false}
            />
          </AreaChart>
        </ResponsiveContainer>
      </Box>
      <SparklineTable points={points} />
    </Box>
  );
}
