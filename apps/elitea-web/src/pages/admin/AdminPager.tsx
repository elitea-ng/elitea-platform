/**
 * The pager under a paged admin list: "Previous", "a–b of total", "Next" and,
 * when the page passes `onPageSize`, a page-size choice. One component for every
 * admin list that pages by limit and offset and answers the total (the elevation
 * list, the model catalogue, the lists of the other admin pages), so they read
 * and behave alike.
 *
 * It renders nothing when everything fits on one page (the first page and a
 * total that is no larger than the page size), so a short list shows no control.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import MenuItem from '@mui/material/MenuItem';
import Select from '@mui/material/Select';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

/** The page sizes the select offers. */
export const ADMIN_PAGE_SIZES: readonly number[] = [25, 50, 100, 200];

export interface AdminPagerProps {
  readonly offset: number;
  readonly pageSize: number;
  /** The rows on this page. */
  readonly shown: number;
  /**
   * How many rows the whole (filtered) list has. `undefined` when the server
   * could not count them: the range then names no total, and Next stays
   * available while full pages follow.
   */
  readonly total: number | undefined;
  readonly onOffset: (offset: number) => void;
  readonly testId: string;
  /** Present when the page lets the reader choose a page size. */
  readonly onPageSize?: (pageSize: number) => void;
  readonly pageSizeOptions?: readonly number[];
}

export function AdminPager({
  offset,
  pageSize,
  shown,
  total,
  onOffset,
  testId,
  onPageSize,
  pageSizeOptions = ADMIN_PAGE_SIZES,
}: AdminPagerProps): ReactNode {
  const onLastPage = total === undefined ? shown < pageSize : offset + shown >= total;
  if (offset === 0 && (total === undefined ? onLastPage : total <= pageSize)) return null;
  const from = shown === 0 ? 0 : offset + 1;
  // While the next page loads, `shown` still counts the page before it: a range
  // must not run past the total for that moment.
  const to = shown === 0 ? 0 : Math.min(offset + shown, total ?? Number.POSITIVE_INFINITY);
  return (
    <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, alignItems: 'center' }} data-testid={testId}>
      <Button size="small" disabled={offset === 0} onClick={() => onOffset(Math.max(0, offset - pageSize))}>
        {t('pages.admin.pager.previous', 'Previous')}
      </Button>
      <Typography variant="bodySmall" color="role.text">
        {total === undefined
          ? t('pages.admin.pager.rangeNoTotal', '{{from}}–{{to}}', { from, to })
          : t('pages.admin.pager.range', '{{from}}–{{to}} of {{total}}', { from, to, total })}
      </Typography>
      <Button size="small" disabled={onLastPage} onClick={() => onOffset(offset + pageSize)}>
        {t('pages.admin.pager.next', 'Next')}
      </Button>
      {onPageSize === undefined ? null : (
        <Select
          size="small"
          value={pageSize}
          inputProps={{ 'aria-label': t('pages.admin.pager.pageSize', 'Rows per page'), 'data-testid': `${testId}-size` }}
          onChange={(event) => onPageSize(Number(event.target.value))}
        >
          {pageSizeOptions.map((size) => (
            <MenuItem key={size} value={size}>{size}</MenuItem>
          ))}
        </Select>
      )}
    </Box>
  );
}
