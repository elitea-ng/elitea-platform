import { useState } from 'react';
import type { ReactElement } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Skeleton from '@mui/material/Skeleton';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DeleteEntityModal } from '@/shared/ui/DeleteEntityModal';
import { EmptyState } from '@/shared/ui/empty-state';

import { notificationErrorMessage } from '../lib/errorMessage';
import type { NotificationDay } from '../lib/timestamp';
import { NotificationRow } from './NotificationRow';
import { NotificationsFeedToolbar } from './NotificationsFeedToolbar';
import { NotificationsToast } from './NotificationsToast';
import { useNotificationsFeed } from './useNotificationsFeed';

const DAYS: readonly NotificationDay[] = ['today', 'yesterday', 'week', 'earlier'];

function dayLabel(day: NotificationDay): string {
  switch (day) {
    case 'today':
      return t('notifications.day.today', 'Today');
    case 'yesterday':
      return t('notifications.day.yesterday', 'Yesterday');
    case 'week':
      return t('notifications.day.week', 'Earlier this week');
    case 'earlier':
      return t('notifications.day.earlier', 'Earlier');
  }
}

export interface NotificationsFeedProps {
  /** The project whose address the list is read from (the person's personal project). */
  readonly projectId: string;
  /** A row to scroll to and mark (`?notification=<id>`, from a push). */
  readonly highlightedId?: string | undefined;
}

type Feed = ReturnType<typeof useNotificationsFeed>;

function FeedStates({ feed }: { readonly feed: Feed }): ReactElement | null {
  const { query, groups, narrowed } = feed;
  if (query.isError) {
    return (
      <Box sx={{ py: 3, textAlign: 'center' }}>
        <Typography role="alert" variant="bodyMedium" color="error" sx={{ mb: 1 }}>
          {notificationErrorMessage(query.error)}
        </Typography>
        <Button size="small" variant="secondary" onClick={() => void query.refetch()}>
          {t('widgets.sidebar.notification.retry', 'Try again')}
        </Button>
      </Box>
    );
  }
  if (query.isPending) {
    return (
      <Box aria-busy="true" aria-label={t('routes.settings.notifications.loading', 'Loading notifications…')}>
        {[0, 1, 2, 3].map((index) => (
          <Skeleton key={index} variant="rounded" height={56} sx={{ mb: 1 }} />
        ))}
      </Box>
    );
  }
  if (groups.length > 0) return null;
  return (
    <EmptyState
      size="section"
      title={narrowed ? t('routes.settings.notifications.emptyFiltered', 'Nothing matches') : t('routes.settings.notifications.empty', 'No notifications yet')}
      description={
        narrowed
          ? t('routes.settings.notifications.emptyFilteredHint', 'Clear the search or choose another kind.')
          : t('routes.settings.notifications.emptyHint', 'Runs that finish, approvals, mentions and security signals show up here.')
      }
    />
  );
}

function DaySections({ feed, projectId, highlightedId }: { readonly feed: Feed } & NotificationsFeedProps): ReactElement {
  return (
    <>
      {DAYS.map((day) => {
        const list = feed.byDay.get(day);
        if (list === undefined) return null;
        return (
          <Box key={day} component="section" aria-labelledby={`notification-day-${day}`} sx={{ mb: 2 }}>
            <Typography id={`notification-day-${day}`} variant="labelMedium" component="h3" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, mb: 0.5 })}>
              {dayLabel(day)}
            </Typography>
            <Box
              component="ul"
              data-testid="notification-list"
              sx={(theme: Theme) => ({ m: 0, p: 0, border: `1px solid ${theme.vars.palette.role.border}`, borderRadius: theme.vars.shape.radiusMd, overflow: 'hidden' })}
            >
              {list.map((group) => (
                <NotificationRow
                  key={group.key}
                  group={group}
                  projectId={projectId}
                  context="page"
                  selected={feed.selected.has(group.latest.id)}
                  onSelectChange={feed.toggle}
                  highlighted={group.ids.includes(highlightedId ?? '')}
                  onMarkError={() => feed.setToast('error')}
                />
              ))}
            </Box>
          </Box>
        );
      })}
    </>
  );
}

/**
 * The notifications page without any page chrome: filters, date groups, rows
 * that stand for equal events, selection, and the states. It knows nothing of
 * the page around it, so the page can sit anywhere.
 */
export function NotificationsFeed({ projectId, highlightedId }: NotificationsFeedProps): ReactElement {
  const feed = useNotificationsFeed(projectId);
  const [deleteOpen, setDeleteOpen] = useState(false);
  const { query, groups, rows, total } = feed;

  return (
    <Box sx={{ width: '100%', maxWidth: '56rem', mx: 'auto' }}>
      <Typography variant="bodySmall" sx={(theme: Theme) => ({ display: 'block', mb: 2, color: theme.vars.palette.role.textMuted })}>
        {t('routes.settings.notifications.scope', 'Shows your notifications from every project and from the platform, whichever project is selected.')}
      </Typography>
      <NotificationsFeedToolbar
        filter={feed.filter}
        onFilter={feed.setFilter}
        kind={feed.kind}
        onKind={feed.setKind}
        search={feed.search}
        onSearch={feed.setSearch}
        selectedCount={feed.selectedCount}
        allSelected={groups.length > 0 && feed.selectedCount === groups.length}
        onSelectAll={feed.selectAll}
        markAsRead={feed.markAsRead}
        onMarkSelected={feed.markSelected}
        onDeleteSelected={() => setDeleteOpen(true)}
      />
      <FeedStates feed={feed} />
      <DaySections feed={feed} projectId={projectId} highlightedId={highlightedId} />
      {query.hasNextPage && (
        <Box sx={{ textAlign: 'center', py: 1 }}>
          <Button variant="secondary" size="small" disabled={query.isFetchingNextPage} onClick={() => void query.fetchNextPage()}>
            {t('routes.settings.notifications.showMore', 'Show more')}
          </Button>
          <Typography variant="bodySmall" sx={(theme: Theme) => ({ display: 'block', mt: 0.5, color: theme.vars.palette.role.textMuted })}>
            {t('routes.settings.notifications.shownOf', 'Showing {{shown}} of {{total}}', { shown: rows.length, total })}
          </Typography>
        </Box>
      )}
      <DeleteEntityModal
        open={deleteOpen}
        onClose={() => setDeleteOpen(false)}
        onConfirm={() => {
          setDeleteOpen(false);
          feed.deleteSelected();
        }}
        confirming={feed.deleting}
        shouldRequestInputName={false}
        name={t('routes.settings.notifications.deleteEntityName', 'selected notifications')}
        copy={{ title: t('routes.settings.notifications.deleteTitle', 'Delete selected notifications') }}
      />
      <NotificationsToast kind={feed.toast} onClose={() => feed.setToast(undefined)} />
    </Box>
  );
}
