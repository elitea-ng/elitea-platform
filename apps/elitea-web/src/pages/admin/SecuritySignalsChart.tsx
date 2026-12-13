/**
 * Signals over time by category (ADR-0058 decision 9, E5.3, issue 2405):
 * one stacked bar per bucket of the range, a segment per category. The
 * chart library is the one the analytics pages use (`recharts`); the
 * categorical slots are `./securityChartPalette.json`, a fixed slot per
 * category (`./securityOverviewModel.ts`).
 *
 * Identity is never colour alone: the legend names every category with its
 * count, the tooltip of a bar names each segment, and the same numbers are
 * a table for a screen reader (the severities are the counts row above).
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import { useTheme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';
import { Bar, BarChart, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts';

import { t } from '@/shared/i18n';
import { visuallyHidden } from '@/shared/lib/visuallyHidden';

import type { SecuritySignalAggregates } from './api/adminSecuritySignalsApi';
import { OTHER_CATEGORY, categoryColor, chartModel, type ChartModel } from './securityOverviewModel';
import { SecurityPanel } from './SecurityPanel';

const HOUR = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' });

function bucketLabel(start: number): string {
  return HOUR.format(new Date(start));
}

function categoryLabel(category: string): string {
  return category === OTHER_CATEGORY ? t('pages.admin.securitySignals.chart.other', 'Other') : category;
}

function useCategoryFill(): (category: string) => string {
  const theme = useTheme();
  return (category) => categoryColor(category) ?? theme.vars.palette.role.textDisabled;
}

function Legend({ model }: { readonly model: ChartModel }): ReactNode {
  const fill = useCategoryFill();
  return (
    <Box component="ul" sx={{ display: 'flex', flexWrap: 'wrap', gap: 2, listStyle: 'none', m: 0, p: 0 }} data-testid="security-chart-legend">
      {model.categories.map((category) => (
        <Box component="li" key={category} sx={{ display: 'flex', alignItems: 'center', gap: 0.5 }} data-testid={`security-chart-legend-${category}`}>
          <Box component="span" aria-hidden sx={(theme) => ({ width: '0.75rem', height: '0.75rem', borderRadius: theme.vars.shape.radiusSm, bgcolor: fill(category) })} />
          <Typography variant="bodySmall" component="span" sx={{ color: 'role.text' }}>
            {categoryLabel(category)} {model.totals[category] ?? 0}
          </Typography>
        </Box>
      ))}
    </Box>
  );
}

/** The same counts as a table, for a screen reader: one row per bucket that holds a signal. */
function ChartTable({ model }: { readonly model: ChartModel }): ReactNode {
  const rows = model.rows.filter((row) => Object.keys(row.counts).length > 0);
  return (
    <Box component="table" sx={visuallyHidden} data-testid="security-chart-table">
      <caption>{t('pages.admin.securitySignals.chart.tableCaption', 'Signals per hour by category')}</caption>
      <thead>
        <tr>
          <th scope="col">{t('pages.admin.securitySignals.chart.bucket', 'Hour')}</th>
          {model.categories.map((category) => (
            <th scope="col" key={category}>
              {categoryLabel(category)}
            </th>
          ))}
        </tr>
      </thead>
      <tbody>
        {rows.map((row) => (
          <tr key={row.bucketStart}>
            <th scope="row">{bucketLabel(row.bucketStart)}</th>
            {model.categories.map((category) => (
              <td key={category}>{row.counts[category] ?? 0}</td>
            ))}
          </tr>
        ))}
      </tbody>
    </Box>
  );
}

function Bars({ model }: { readonly model: ChartModel }): ReactNode {
  const theme = useTheme();
  const fill = useCategoryFill();
  const ink = theme.vars.palette.role.textMuted;
  const tick = { fill: ink, fontSize: theme.typography.labelSmall.fontSize };
  const data = model.rows.map((row) => ({ bucket: bucketLabel(row.bucketStart), ...row.counts }));
  return (
    <Box sx={{ width: '100%', height: '12.5rem' }} aria-hidden>
      <ResponsiveContainer width="100%" height="100%">
        <BarChart data={data} barCategoryGap={2}>
          <XAxis dataKey="bucket" tick={tick} axisLine={{ stroke: theme.vars.palette.role.border }} tickLine={false} minTickGap={24} />
          <YAxis allowDecimals={false} tick={tick} axisLine={false} tickLine={false} width={32} />
          <Tooltip
            cursor={{ fill: theme.vars.palette.role.hover }}
            contentStyle={{ background: theme.vars.palette.role.elevated, border: `1px solid ${theme.vars.palette.role.border}` }}
            labelStyle={{ color: theme.vars.palette.role.text }}
            itemStyle={{ color: theme.vars.palette.role.text }}
          />
          {model.categories.map((category, index) => (
            <Bar
              key={category}
              dataKey={category}
              name={categoryLabel(category)}
              stackId="signals"
              fill={fill(category)}
              stroke={theme.vars.palette.role.surface}
              strokeWidth={2}
              isAnimationActive={false}
              {...(index === model.categories.length - 1 ? { radius: [4, 4, 0, 0] as [number, number, number, number] } : {})}
            />
          ))}
        </BarChart>
      </ResponsiveContainer>
    </Box>
  );
}

export function SecuritySignalsChart({ aggregates }: { readonly aggregates: SecuritySignalAggregates }): ReactNode {
  const model = chartModel(aggregates);
  return (
    <SecurityPanel title={t('pages.admin.securitySignals.chart.title', 'Signals over time by category')} testId="security-chart">
      {model.categories.length === 0 ? (
        <Typography variant="bodySmall" sx={{ color: 'role.text' }} data-testid="security-chart-empty">
          {t('pages.admin.securitySignals.chart.empty', 'No signal in this range.')}
        </Typography>
      ) : (
        <>
          <Legend model={model} />
          <Bars model={model} />
          <ChartTable model={model} />
          {model.otherMembers.length > 0 ? (
            <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="security-chart-other">
              {t('pages.admin.securitySignals.chart.otherMembers', 'Other: {{categories}}', {
                categories: model.otherMembers.join(', '),
              })}
            </Typography>
          ) : null}
        </>
      )}
    </SecurityPanel>
  );
}
