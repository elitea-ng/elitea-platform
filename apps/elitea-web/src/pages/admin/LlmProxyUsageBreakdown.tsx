/**
 * One breakdown of the LLM usage report (by model, by project, by member) and
 * the number formats it shares with the rest of `./LlmProxyUsagePanel`.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { GridTable, GridTableBody, GridTableHeader, GridTableRow, type GridTableColumn } from '@/shared/ui/grid-table';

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
 * The tracks of `breakdownColumns`, shared by the header and the rows. The
 * figures have a least width, because a cell cuts what does not fit and a cut
 * amount reads as another amount.
 */
const GRID_TEMPLATE = 'minmax(8rem, 2fr) minmax(5rem, 1.2fr) minmax(6rem, 1fr) minmax(8rem, 1.2fr) minmax(7rem, 1fr)';
/** The least widths above, added up: narrower than this, the table scrolls sideways. */
const TABLE_MIN_WIDTH = '34rem';

/**
 * A metered tool row has no tokens: it is labelled as the tool and shows the
 * units it was billed in.
 */
function breakdownColumns(title: string, detailHeading: string): readonly GridTableColumn<LlmUsageSlice>[] {
  return [
    {
      field: 'label',
      label: title,
      render: (row) => (row.operation === 'tool' ? meteredRowLabel(row.label, row.detail) : row.label),
    },
    { field: 'detail', label: detailHeading },
    {
      field: 'requests',
      label: t('pages.admin.llmProxy.usage.requests', 'Requests'),
      align: 'right',
      render: (row) => <Figure>{countLabel(row.requests)}</Figure>,
    },
    {
      field: 'tokens',
      label: t('pages.admin.llmProxy.usage.tokens', 'Tokens'),
      align: 'right',
      render: (row) => (
        <Figure>
          {row.operation === 'tool' ? meteredUnitsLabel(row.units ?? 0, row.unit) : countLabel(row.total_tokens)}
        </Figure>
      ),
    },
    {
      field: 'spend',
      label: t('pages.admin.llmProxy.usage.spend', 'Spend'),
      align: 'right',
      render: (row) => <Figure>{costLabel(row.cost_usd)}</Figure>,
    },
  ];
}

/** A number, against the right edge of its cell. */
function Figure({ children }: { readonly children: string }): ReactNode {
  return <Typography variant="bodyMedium">{children}</Typography>;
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
  const columns = breakdownColumns(title, detailHeading);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: '0.5rem', flex: `1 1 ${rows.length > 0 ? TABLE_MIN_WIDTH : '22rem'}`, minWidth: 0 }}>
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
        <Box sx={{ overflowX: 'auto' }}>
          <Box sx={{ minWidth: TABLE_MIN_WIDTH }}>
            <GridTable data-testid={testId}>
              <GridTableHeader columns={columns} gridTemplateColumns={GRID_TEMPLATE} />
              <GridTableBody>
                {rows.map((row) => (
                  <GridTableRow key={row.key} row={row} columns={columns} gridTemplateColumns={GRID_TEMPLATE} />
                ))}
              </GridTableBody>
            </GridTable>
          </Box>
        </Box>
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
