/**
 * One breakdown of the LLM usage report (by model, by project, by member) and
 * the number formats it shares with the rest of `./LlmProxyUsagePanel`.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Paper from '@mui/material/Paper';
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableContainer from '@mui/material/TableContainer';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { AdminPager } from './AdminPager';
import { LLM_USAGE_PAGE_SIZE, type LlmUsageSlice } from './api/adminLlmUsageApi';
import { meteredRowLabel, meteredUnitsLabel } from './meteredToolLabels';
import { useClampOffset } from './useAdminListUrlState';

/**
 * Money, at a precision that separates "billed something" from "billed nothing".
 *
 * Same rule as the catalogue's `costLabel`, and it exists for the same reason:
 * an uncatalogued audio model bills zero and no budget can stop it, so rounding
 * a real sub-cent spend to `$0.0000` would hide the one distinction this surface
 * is here to make visible.
 */
export function costLabel(value: number): string {
  if (value > 0 && value < 0.0001) return '<$0.0001';
  return `$${value.toFixed(4)}`;
}

/** Thousands separators, so a seven-digit token count is readable at a glance. */
export function countLabel(value: number): string {
  return value.toLocaleString('en-US');
}

/**
 * One breakdown table, with its own failure, its own empty state and its own
 * pager.
 *
 * The three breakdowns differ only in their heading and the meaning of the
 * secondary column, so they share this component: three copies would be three
 * places for the "a failed section renders as an empty one" mistake to come
 * back.
 */
export function UsageBreakdown({
  title,
  detailHeading,
  rows,
  total,
  offset,
  onOffset,
  error,
  testId,
}: {
  readonly title: string;
  readonly detailHeading: string;
  readonly rows: readonly LlmUsageSlice[];
  /** How many rows the whole breakdown has. */
  readonly total: number;
  readonly offset: number;
  readonly onOffset: (offset: number) => void;
  readonly error: string | undefined;
  readonly testId: string;
}): ReactNode {
  // A section that failed has no rows and no total: that is not a page past the end.
  useClampOffset(error === undefined, { offset, pageSize: LLM_USAGE_PAGE_SIZE, shown: rows.length, total }, onOffset);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: '0.5rem', flex: '1 1 22rem' }}>
      <Typography variant="headingSmall">
        {title}
      </Typography>

      {/* Stated where the table would be. A breakdown that FAILED and one with
          no spend in it look identical otherwise, and the second is the
          reassuring reading an operator would take. */}
      {error !== undefined ? (
        <Alert severity="warning" data-testid={`${testId}-error`}>
          {error}
        </Alert>
      ) : null}

      {error === undefined && rows.length === 0 ? (
        <Typography variant="bodySmall" color="text.secondary" data-testid={`${testId}-empty`}>
          {t('pages.admin.llmProxy.usage.noRows', 'No billed requests in this window.')}
        </Typography>
      ) : null}

      {rows.length > 0 ? (
        <TableContainer component={Paper} variant="outlined">
          <Table size="small" data-testid={testId}>
            <TableHead>
              <TableRow>
                <TableCell>{title}</TableCell>
                <TableCell>{detailHeading}</TableCell>
                <TableCell align="right">
                  {t('pages.admin.llmProxy.usage.requests', 'Requests')}
                </TableCell>
                <TableCell align="right">
                  {t('pages.admin.llmProxy.usage.tokens', 'Tokens')}
                </TableCell>
                <TableCell align="right">{t('pages.admin.llmProxy.usage.spend', 'Spend')}</TableCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {rows.map((row) => {
                // A metered tool row has no tokens: it is labelled as the
                // tool and shows the units it was billed in.
                const tool = row.operation === 'tool';
                return (
                  <TableRow key={row.key} data-operation={row.operation}>
                    <TableCell>{tool ? meteredRowLabel(row.label, row.detail) : row.label}</TableCell>
                    <TableCell>
                      <Typography variant="bodySmall" color="text.secondary">
                        {row.detail}
                      </Typography>
                    </TableCell>
                    <TableCell align="right">{countLabel(row.requests)}</TableCell>
                    <TableCell align="right">
                      {tool ? meteredUnitsLabel(row.units ?? 0, row.unit) : countLabel(row.total_tokens)}
                    </TableCell>
                    <TableCell align="right">{costLabel(row.cost_usd)}</TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </TableContainer>
      ) : null}

      <AdminPager
        offset={offset}
        pageSize={LLM_USAGE_PAGE_SIZE}
        shown={rows.length}
        total={total}
        onOffset={onOffset}
        testId={`${testId}-pager`}
      />
    </Box>
  );
}
