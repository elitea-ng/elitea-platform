import type { ReactElement, SyntheticEvent } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import FormControlLabel from '@mui/material/FormControlLabel';
import type { Theme } from '@mui/material/styles';
import Tab from '@mui/material/Tab';
import Tabs from '@mui/material/Tabs';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { visuallyHidden } from '@/shared/lib/visuallyHidden';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';

import type { NotificationKind } from '../lib/describe';

export type FeedFilter = 'all' | 'unread';
export type FeedKind = NotificationKind | 'any';

const FEED_KINDS: readonly FeedKind[] = ['any', 'security', 'agents', 'conversations', 'account', 'data'];

function kindLabel(kind: FeedKind): string {
  switch (kind) {
    case 'any':
      return t('notifications.kind.any', 'All kinds');
    case 'security':
      return t('notifications.kind.security', 'Security');
    case 'agents':
      return t('notifications.kind.agents', 'Agents and runs');
    case 'conversations':
      return t('notifications.kind.conversations', 'Conversations');
    case 'account':
      return t('notifications.kind.account', 'Account');
    case 'data':
      return t('notifications.kind.data', 'Data and files');
  }
}

export interface NotificationsFeedToolbarProps {
  readonly filter: FeedFilter;
  readonly onFilter: (value: FeedFilter) => void;
  readonly kind: FeedKind;
  readonly onKind: (value: FeedKind) => void;
  readonly search: string;
  readonly onSearch: (value: string) => void;
  readonly selectedCount: number;
  readonly allSelected: boolean;
  readonly onSelectAll: () => void;
  readonly markAsRead: boolean;
  readonly onMarkSelected: () => void;
  readonly onDeleteSelected: () => void;
}

export function NotificationsFeedToolbar(props: NotificationsFeedToolbarProps): ReactElement {
  const { filter, onFilter, kind, onKind, search, onSearch, selectedCount, allSelected, onSelectAll, markAsRead, onMarkSelected, onDeleteSelected } = props;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5, mb: 2 }}>
      <Box sx={{ display: 'flex', flexWrap: 'wrap', alignItems: 'center', justifyContent: 'space-between', gap: 1.5 }}>
        <Tabs
          value={filter}
          onChange={(_event: SyntheticEvent, value: FeedFilter) => onFilter(value)}
          aria-label={t('routes.settings.notifications.filter', 'Show notifications')}
          sx={{ minHeight: 36 }}
        >
          <Tab value="all" label={t('widgets.sidebar.notification.all', 'All')} sx={{ minHeight: 36 }} />
          <Tab value="unread" label={t('widgets.sidebar.notification.unread', 'Unread')} sx={{ minHeight: 36 }} />
        </Tabs>
        <SimpleSearchBar
          value={search}
          onChange={onSearch}
          debounceMs={600}
          placeholder={t('routes.settings.notifications.searchPlaceholder', 'Search')}
          aria-label={t('shared.ui.settings.header.search', 'Search')}
          sx={{ width: { xs: '100%', sm: '15rem' } }}
        />
      </Box>
      <Box component="fieldset" sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, border: 0, m: 0, p: 0, minWidth: 0 }}>
        <Box component="legend" sx={visuallyHidden}>
          {t('routes.settings.notifications.kindFilter', 'Kind')}
        </Box>
        {FEED_KINDS.map((value) => (
          <Chip
            key={value}
            label={kindLabel(value)}
            size="small"
            clickable
            aria-pressed={kind === value}
            onClick={() => onKind(value)}
            variant={kind === value ? 'filled' : 'outlined'}
            sx={(theme: Theme) => (kind === value ? { color: theme.vars.palette.role.primaryText, fontWeight: 700 } : {})}
          />
        ))}
      </Box>
      <Box sx={{ display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 1, minHeight: 32 }}>
        <FormControlLabel
          sx={{ m: 0, gap: 0.5 }}
          control={
            <BaseCheckbox
              size="small"
              checked={allSelected}
              indeterminate={selectedCount > 0 && !allSelected}
              onChange={onSelectAll}
              aria-label={t('routes.settings.notifications.selectAllShown', 'Select all shown')}
            />
          }
          label={<Typography variant="bodySmall">{t('routes.settings.notifications.selectAllLabel', 'Select all')}</Typography>}
        />
        {selectedCount > 0 && (
          <>
            <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="notification-selected-count">
              {t('routes.settings.notifications.selectedCount', '{{count}} selected', { count: selectedCount })}
            </Typography>
            <Button
              variant="secondary"
              size="small"
              data-testid="notification-mark-toggle-button"
              onClick={onMarkSelected}
            >
              {markAsRead ? t('routes.settings.notifications.markRead', 'Mark selected as read') : t('routes.settings.notifications.markUnread', 'Mark selected as unread')}
            </Button>
            <Button variant="secondary" color="alarm" size="small" data-testid="notification-delete-button" onClick={onDeleteSelected}>
              {t('routes.settings.notifications.deleteSelected', 'Delete')}
            </Button>
          </>
        )}
      </Box>
    </Box>
  );
}
