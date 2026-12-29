import { useCallback, useMemo, useState } from 'react';

import { useBulkDeleteNotifications, useBulkMarkSeenNotifications, useNotificationsInfiniteList } from '../api/useNotifications';
import { idsToMarkRead } from '../api/siblings';
import { describeNotification } from '../lib/describe';
import { groupNotifications } from '../lib/group';
import type { NotificationGroup } from '../lib/group';
import { notificationDay } from '../lib/timestamp';
import type { NotificationDay } from '../lib/timestamp';
import type { FeedFilter, FeedKind } from './NotificationsFeedToolbar';
import type { NotificationToastKind } from './NotificationsToast';

const PAGE_SIZE = 100;
const SEARCH_MIN_LENGTH = 2;

function readParams(filter: FeedFilter, term: string): Record<string, string | boolean> {
  return {
    sort_by: 'created_at',
    sort_order: 'desc',
    ...(filter === 'unread' ? { only_new: true } : {}),
    ...(term === '' ? {} : { search: term }),
  };
}

/** The feed's reads and writes: filters, the loaded rows as groups by day, selection, and the bulk actions. */
export function useNotificationsFeed(projectId: string) {
  const [filter, setFilterState] = useState<FeedFilter>('all');
  const [kind, setKind] = useState<FeedKind>('any');
  const [search, setSearch] = useState('');
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [toast, setToast] = useState<NotificationToastKind>();

  const term = search.length < SEARCH_MIN_LENGTH ? '' : search;
  const query = useNotificationsInfiniteList({ projectId, pageSize: PAGE_SIZE, params: readParams(filter, term) });
  const bulkDelete = useBulkDeleteNotifications();
  const bulkMark = useBulkMarkSeenNotifications();

  const rows = useMemo(() => query.data?.pages.flatMap((page) => page.rows) ?? [], [query.data]);
  const groups = useMemo(
    () => groupNotifications(rows).filter((group) => kind === 'any' || describeNotification(group.latest).kind === kind),
    [rows, kind],
  );
  const byDay = useMemo(() => {
    const map = new Map<NotificationDay, NotificationGroup[]>();
    for (const group of groups) {
      const day = notificationDay(group.latest.createdAt);
      map.set(day, [...(map.get(day) ?? []), group]);
    }
    return map;
  }, [groups]);

  const selectedGroups = groups.filter((group) => selected.has(group.latest.id));
  const selectedIds = selectedGroups.flatMap((group) => group.ids);
  const markAsRead = selectedGroups.some((group) => !group.isSeen);

  const setFilter = useCallback((value: FeedFilter) => {
    setFilterState(value);
    setSelected(new Set());
  }, []);
  const toggle = useCallback((id: string) => {
    setSelected((previous) => {
      const next = new Set(previous);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }, []);
  const selectAll = useCallback(() => {
    setSelected((previous) => (previous.size === groups.length ? new Set() : new Set(groups.map((group) => group.latest.id))));
  }, [groups]);

  const done = useCallback((kindOfToast: NotificationToastKind) => {
    setSelected(new Set());
    setToast(kindOfToast);
  }, []);
  const markSelected = useCallback(() => {
    if (selectedIds.length === 0) return;
    const wanted = markAsRead ? Promise.all(selectedGroups.map((group) => idsToMarkRead(projectId, group))).then((lists) => [...new Set(lists.flat())]) : Promise.resolve(selectedIds);
    void wanted.then((ids) => bulkMark.mutate({ projectId, ids, isSeen: markAsRead }, { onSuccess: () => done(markAsRead ? 'read' : 'unread'), onError: () => setToast('error') }));
  }, [bulkMark, projectId, selectedGroups, selectedIds, markAsRead, done]);
  const deleteSelected = useCallback(() => {
    if (selectedIds.length === 0) return;
    bulkDelete.mutate({ projectId, ids: selectedIds }, { onSuccess: () => done('deleted'), onError: () => setToast('error') });
  }, [bulkDelete, projectId, selectedIds, done]);

  return {
    query,
    rows,
    total: query.data?.pages[0]?.total ?? 0,
    groups,
    byDay,
    filter,
    setFilter,
    kind,
    setKind,
    search,
    setSearch,
    narrowed: filter === 'unread' || kind !== 'any' || term !== '',
    selected,
    selectedCount: selectedGroups.length,
    markAsRead,
    toggle,
    selectAll,
    markSelected,
    deleteSelected,
    deleting: bulkDelete.isPending,
    toast,
    setToast,
  };
}
