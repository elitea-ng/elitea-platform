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

import Chip from '@mui/material/Chip';
import Stack from '@mui/material/Stack';
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableContainer from '@mui/material/TableContainer';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import Typography from '@mui/material/Typography';

import type { ElevationReviewChange, ElevationReviewChanges } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { formatTimestamp } from './auditFormat';
import { BreakGlassPager } from './BreakGlassPager';
import { REVIEW_CHANGES_PAGE_SIZE } from './api/adminBreakGlassReviewApi';

/** The route prefixes of the identity trust writes a sealed elevation exists to make. */
const TRUST_REPAIR_ROUTES: readonly string[] = ['/api/v2/admin/identity_providers/', '/api/v2/admin/scim_clients/'];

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
      <Chip
        size="small"
        color="warning"
        label={t('pages.admin.breakGlass.review.trustRepair', 'Identity trust repaired')}
        data-testid="break-glass-review-change-trust"
      />
    );
  }
  if (rank === 1) {
    return (
      <Chip
        size="small"
        color="warning"
        variant="outlined"
        label={t('pages.admin.breakGlass.review.flagged', 'Flagged')}
        data-testid="break-glass-review-change-flagged"
      />
    );
  }
  return null;
}

export interface BreakGlassReviewChangesProps {
  readonly changes: ElevationReviewChanges;
  readonly sealed: boolean;
  readonly offset: number;
  readonly onOffset: (offset: number) => void;
}

export function BreakGlassReviewChanges({ changes, sealed, offset, onOffset }: BreakGlassReviewChangesProps): ReactNode {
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
        <TableContainer>
          <Table size="small" aria-label={t('pages.admin.breakGlass.review.changesLabel', 'Changes under the elevation')}>
            <TableHead>
              <TableRow>
                <TableCell>{t('pages.admin.breakGlass.review.column.at', 'When')}</TableCell>
                <TableCell>{t('pages.admin.breakGlass.review.column.action', 'Action')}</TableCell>
                <TableCell>{t('pages.admin.breakGlass.review.column.target', 'Target')}</TableCell>
                <TableCell>{t('pages.admin.breakGlass.review.column.status', 'Status')}</TableCell>
                <TableCell>{t('pages.admin.breakGlass.review.column.mark', 'Review')}</TableCell>
              </TableRow>
            </TableHead>
            <TableBody>
              {rows.map((change) => (
                <TableRow key={change.id} data-testid="break-glass-review-change" data-change-id={change.id}>
                  <TableCell>{formatTimestamp(change.at)}</TableCell>
                  <TableCell>
                    <Typography variant="bodyMedium" data-testid="break-glass-review-change-action">
                      {change.action}
                    </Typography>
                    <Typography variant="bodySmall" color="role.text" sx={{ overflowWrap: 'anywhere' }}>
                      {`${change.method} ${change.route}`}
                    </Typography>
                  </TableCell>
                  <TableCell sx={{ overflowWrap: 'anywhere' }}>
                    {[change.entity_type, change.entity_name ?? change.entity_id].filter((part) => part !== null).join(' ') ||
                      '—'}
                  </TableCell>
                  <TableCell>{change.status}</TableCell>
                  <TableCell>
                    <ChangeMarks rank={rankOf(change, sealed)} />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </TableContainer>
      )}
      <BreakGlassPager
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
