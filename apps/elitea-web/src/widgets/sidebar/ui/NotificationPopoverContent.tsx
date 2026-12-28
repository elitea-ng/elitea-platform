import { useCallback, useMemo, useState } from 'react';
import type { ReactNode, SyntheticEvent, UIEvent as ReactUIEvent } from 'react';

import { useNavigate } from '@tanstack/react-router';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import IconButton from '@mui/material/IconButton';
import Skeleton from '@mui/material/Skeleton';
import type { Theme } from '@mui/material/styles';
import Tab from '@mui/material/Tab';
import Tabs from '@mui/material/Tabs';
import Typography from '@mui/material/Typography';
import CloseIcon from '@mui/icons-material/Close';
import NotificationsNoneOutlined from '@mui/icons-material/NotificationsNoneOutlined';

import {
  NOTIFICATIONS_PAGE_PATH,
  NotificationRow,
  groupNotifications,
  notificationErrorMessage,
  useBulkMarkSeenNotifications,
  useNotificationsInfiniteList,
} from '@/features/notifications';
import { t } from '@/shared/i18n';

/** One group of rows per request; the next group loads when the list is scrolled near its end. */
const POPOVER_GROUP_SIZE = 100;
const SCROLL_LOAD_MORE_THRESHOLD_PX = 48;

type Filter = 'unread' | 'all';

export interface NotificationPopoverContentProps {
  readonly projectId: string;
  readonly onClose: () => void;
}

export function NotificationPopoverContent({ projectId, onClose }: NotificationPopoverContentProps): ReactNode {
  const navigate = useNavigate();
  const [filter, setFilter] = useState<Filter>('unread');
  const [markError, setMarkError] = useState<string | undefined>();
  const { data, isPending, isError, error, refetch, isFetchingNextPage, hasNextPage, fetchNextPage } = useNotificationsInfiniteList({
    projectId,
    pageSize: POPOVER_GROUP_SIZE,
    ...(filter === 'unread' ? { params: { only_new: true } } : {}),
  });
  const markAll = useBulkMarkSeenNotifications();
  // Every loaded group of rows stays on screen once the next one has loaded.
  const rows = useMemo(() => data?.pages.flatMap((page) => page.rows) ?? [], [data]);
  const groups = useMemo(() => groupNotifications(rows), [rows]);
  const hasUnread = rows.some((row) => !row.isSeen);

  const handleMarkAll = useCallback(() => {
    markAll.mutate({ projectId, ids: 'all', isSeen: true }, { onError: (failure) => setMarkError(notificationErrorMessage(failure)) });
  }, [projectId, markAll]);

  const handleSeeAll = useCallback(() => {
    void navigate({ to: NOTIFICATIONS_PAGE_PATH });
    onClose();
  }, [navigate, onClose]);

  const handleScroll = useCallback(
    (event: ReactUIEvent<HTMLDivElement>) => {
      if (!hasNextPage || isFetchingNextPage) return;
      const target = event.currentTarget;
      if (target.scrollHeight - target.scrollTop - target.clientHeight <= SCROLL_LOAD_MORE_THRESHOLD_PX) void fetchNextPage();
    },
    [hasNextPage, isFetchingNextPage, fetchNextPage],
  );

  const handleFilter = useCallback((_event: SyntheticEvent, value: Filter) => setFilter(value), []);

  return (
    <Box
      sx={(theme: Theme) => ({
        backgroundColor: theme.vars.palette.role.surface,
        width: 'min(25rem, calc(100vw - 1rem))',
        display: 'flex',
        flexDirection: 'column',
        overflow: 'hidden',
      })}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, px: 2, pt: 1.5 }}>
        <Typography variant="labelMedium" component="h2" sx={{ flex: 1 }}>
          {t('widgets.sidebar.notification.title', 'Notifications')}
        </Typography>
        <Button size="small" variant="text" onClick={handleMarkAll} disabled={!hasUnread || markAll.isPending}>
          {t('widgets.sidebar.notification.markAllRead', 'Mark all as read')}
        </Button>
        <IconButton size="small" aria-label={t('widgets.sidebar.notification.close', 'Close notifications')} onClick={onClose}>
          <CloseIcon fontSize="small" />
        </IconButton>
      </Box>
      <Tabs
        value={filter}
        onChange={handleFilter}
        aria-label={t('widgets.sidebar.notification.filter', 'Show notifications')}
        sx={(theme: Theme) => ({ minHeight: 36, px: 1, borderBottom: `1px solid ${theme.vars.palette.role.border}` })}
      >
        <Tab value="unread" label={t('widgets.sidebar.notification.unread', 'Unread')} sx={{ minHeight: 36 }} />
        <Tab value="all" label={t('widgets.sidebar.notification.all', 'All')} sx={{ minHeight: 36 }} />
      </Tabs>

      {markError !== undefined && (
        <Typography role="alert" variant="bodySmall" sx={(theme: Theme) => ({ color: theme.vars.palette.role.danger, px: 2, py: 1 })}>
          {markError}
        </Typography>
      )}

      <Box data-testid="sidebar-notification-scroll-area" onScroll={handleScroll} sx={{ maxHeight: 'min(30rem, 65vh)', minHeight: '8rem', overflowY: 'auto' }}>
        {groups.length > 0 && (
          <Box component="ul" sx={{ m: 0, p: 0 }}>
            {groups.map((group) => (
              <NotificationRow key={group.key} group={group} projectId={projectId} context="panel" onOpen={onClose} onMarkError={setMarkError} />
            ))}
          </Box>
        )}
        {isPending && <Loading />}
        {isError && (
          <Box role="alert" sx={{ p: 3, textAlign: 'center' }}>
            <Typography variant="bodySmall" sx={{ display: 'block', mb: 1 }}>
              {notificationErrorMessage(error)}
            </Typography>
            <Button size="small" variant="secondary" onClick={() => void refetch()}>
              {t('widgets.sidebar.notification.retry', 'Try again')}
            </Button>
          </Box>
        )}
        {!isPending && !isError && groups.length === 0 && <Empty filter={filter} />}
        {groups.length > 0 && isFetchingNextPage && <Loading rowsCount={1} />}
      </Box>

      <Button
        variant="text"
        onClick={handleSeeAll}
        sx={(theme: Theme) => ({ borderTop: `1px solid ${theme.vars.palette.role.border}`, py: 1 })}
      >
        {t('widgets.sidebar.notification.seeAll', 'See all notifications')}
      </Button>
    </Box>
  );
}

function Loading({ rowsCount = 3 }: { readonly rowsCount?: number }): ReactNode {
  return (
    <Box aria-busy="true" aria-label={t('widgets.sidebar.notification.loading', 'Loading…')} sx={{ px: 2, py: 1 }}>
      {Array.from({ length: rowsCount }, (_, index) => (
        <Box key={index} sx={{ display: 'flex', gap: 1.5, py: 1 }}>
          <Skeleton variant="circular" width={20} height={20} />
          <Box sx={{ flex: 1 }}>
            <Skeleton width="70%" />
            <Skeleton width="45%" />
          </Box>
        </Box>
      ))}
    </Box>
  );
}

export function Empty({ filter }: { readonly filter: Filter }): ReactNode {
  return (
    <Box data-testid="sidebar-notification-empty" sx={{ p: 4, textAlign: 'center', display: 'flex', flexDirection: 'column', alignItems: 'center', gap: 1 }}>
      <NotificationsNoneOutlined aria-hidden sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, width: 32, height: 32 })} />
      <Typography variant="labelMedium">
        {filter === 'unread' ? t('widgets.sidebar.notification.empty', 'No new notifications right now') : t('widgets.sidebar.notification.emptyAll', 'No notifications yet')}
      </Typography>
      <Typography variant="bodySmall" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
        {filter === 'unread'
          ? t('widgets.sidebar.notification.emptyHint', 'You are up to date. Read ones are under All.')
          : t('widgets.sidebar.notification.emptyAllHint', 'Runs that finish, approvals, mentions and security signals show up here.')}
      </Typography>
    </Box>
  );
}
