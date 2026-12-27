/**
 * The changes made under an elevation, as its review reads them (ADR-0059
 * decision 5, "Review after use"; R3.11, issue 2542): the admin audit rows
 * that carry the elevation's id, flagged ones first.
 *
 * On the sealed path, identity trust repaired at the `super_admin` level is
 * the purpose of the path, so it is the first thing the review shows (the
 * ADR, "So an elevation cannot make itself permanent"). Those are the
 * routes the action table admits only under a sealed elevation
 * (`critical(sealed)` in `internal/adminaccess/action_rows.go`): the identity
 * provider and SCIM client trust writes. The route sorts flagged rows first
 * and pages by 200, so they are on the first page; the console orders that
 * page: trust repair (sealed path), then flagged, then the rest, each by time.
 */
import type { ReactNode } from 'react';

import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import type { ElevationReviewChange, ElevationReviewChanges } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, formatDateTime, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { AdminPager } from './AdminPager';
import { REVIEW_CHANGES_PAGE_SIZE } from './api/adminBreakGlassReviewApi';

/**
 * The route prefixes of the identity trust writes a sealed elevation exists to make. A change row keeps the route
 * it was written under, so a review of an elevation from before the new address holds the old spelling and a
 * later one the new: both are matched.
 */
const TRUST_REPAIR_ROUTES: readonly string[] = [
  '/api/v2/console/identity_providers/',
  '/api/v2/console/scim_clients/',
  '/api/v2/admin/identity_providers/', // Until 9.x: rows written before the address changed
  '/api/v2/admin/scim_clients/', // Until 9.x: rows written before the address changed
];

function isTrustRepair(change: ElevationReviewChange): boolean {
  return TRUST_REPAIR_ROUTES.some((prefix) => change.route.startsWith(prefix));
}

type Rank = 0 | 1 | 2;

function rankOf(change: ElevationReviewChange, sealed: boolean): Rank {
  if (sealed && isTrustRepair(change)) return 0;
  return change.flagged ? 1 : 2;
}

/** The page in review order: trust repair on the sealed path, then flagged, then the rest; each by time. */
function reviewOrder(rows: readonly ElevationReviewChange[], sealed: boolean): ElevationReviewChange[] {
  return [...rows].sort(
    (a, b) => rankOf(a, sealed) - rankOf(b, sealed) || Date.parse(a.at) - Date.parse(b.at) || a.id - b.id,
  );
}

function ChangeMarks({ rank }: { readonly rank: Rank }) {
  if (rank === 0) {
    return (
      <span data-testid="break-glass-review-change-trust">
        <StatusChip
          variant="chip"
          tone="warning"
          label={t('pages.admin.breakGlass.review.trustRepair', 'Identity trust repaired')}
        />
      </span>
    );
  }
  if (rank === 1) {
    return (
      <span data-testid="break-glass-review-change-flagged">
        <StatusChip variant="chip" tone="warning" label={t('pages.admin.breakGlass.review.flagged', 'Flagged')} />
      </span>
    );
  }
  return null;
}

function changeColumns(sealed: boolean): GridTableColumn<ElevationReviewChange>[] {
  return [
    {
      field: 'at',
      label: t('pages.admin.breakGlass.review.column.at', 'When'),
      width: '11rem',
      render: (change) => formatDateTime(change.at),
    },
    {
      field: 'action',
      label: t('pages.admin.breakGlass.review.column.action', 'Action'),
      width: 'minmax(12rem, 1.6fr)',
      render: (change) => (
        <div>
          <Typography variant="bodyMedium" component="div" data-testid="break-glass-review-change-action">
            {change.action}
          </Typography>
          <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted', overflowWrap: 'anywhere' }}>
            {`${change.method} ${change.route}`}
          </Typography>
        </div>
      ),
    },
    {
      field: 'target',
      label: t('pages.admin.breakGlass.review.column.target', 'Target'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 760,
      render: (change) =>
        [change.entity_type, change.entity_name ?? change.entity_id].filter((part) => part !== null).join(' ') || '—',
    },
    {
      field: 'status',
      label: t('pages.admin.breakGlass.review.column.status', 'Status'),
      width: '6rem',
      hideBelow: 640,
      render: (change) => String(change.status),
    },
    {
      field: 'mark',
      label: t('pages.admin.breakGlass.review.column.mark', 'Review'),
      width: 'minmax(9rem, 1fr)',
      render: (change) => <ChangeMarks rank={rankOf(change, sealed)} />,
    },
  ];
}

export interface BreakGlassReviewChangesProps {
  readonly changes: ElevationReviewChanges;
  readonly sealed: boolean;
  readonly offset: number;
  readonly onOffset: (offset: number) => void;
}

export function BreakGlassReviewChanges({
  changes,
  sealed,
  offset,
  onOffset,
}: BreakGlassReviewChangesProps): ReactNode {
  const rows = reviewOrder(changes.rows, sealed);
  return (
    <Stack spacing={1} component="section" data-testid="break-glass-review-changes">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.breakGlass.review.changes', 'Changes made under the elevation ({{count}})', {
          count: changes.total,
        })}
      </Typography>
      {rows.length === 0 ? (
        <Typography variant="bodySmall" color="role.text" data-testid="break-glass-review-no-changes">
          {t('pages.admin.breakGlass.review.noChanges', 'No administration change was made under this elevation.')}
        </Typography>
      ) : (
        <DataTable
          label={t('pages.admin.breakGlass.review.changesLabel', 'Changes under the elevation')}
          columns={changeColumns(sealed)}
          rows={rows}
          getRowKey={(change) => String(change.id)}
          getRowTestId={() => 'break-glass-review-change'}
          getRowData={(change) => ({ 'data-change-id': String(change.id) })}
          data-testid="break-glass-review-changes-table"
        />
      )}
      <AdminPager
        offset={offset}
        pageSize={REVIEW_CHANGES_PAGE_SIZE}
        shown={changes.rows.length}
        total={changes.total}
        onOffset={onOffset}
        testId="break-glass-review-changes-pager"
      />
    </Stack>
  );
}
