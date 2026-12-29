import { useCallback, useEffect, useRef } from 'react';
import type { MouseEvent, ReactElement } from 'react';

import { useNavigate } from '@tanstack/react-router';

import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Link from '@mui/material/Link';
import type { Theme } from '@mui/material/styles';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import CheckCircleOutlined from '@mui/icons-material/CheckCircleOutlined';
import ErrorOutlined from '@mui/icons-material/ErrorOutlined';
import InfoOutlined from '@mui/icons-material/InfoOutlined';
import WarningAmber from '@mui/icons-material/WarningAmber';

import { i18n, t } from '@/shared/i18n';
import { visuallyHidden } from '@/shared/lib/visuallyHidden';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import { MarkReadIcon } from '@/shared/ui/icons/mark-read-icon';
import { MarkUnreadIcon } from '@/shared/ui/icons/mark-unread-icon';

import { useBulkMarkSeenNotifications } from '../api/useNotifications';
import { describeNotification } from '../lib/describe';
import type { NotificationDescription, NotificationSeverity, NotificationTarget } from '../lib/describe';
import { idsToMarkRead } from '../api/siblings';
import { notificationErrorMessage } from '../lib/errorMessage';
import type { NotificationGroup } from '../lib/group';
import { notificationBaseUrl } from '../lib/routes';
import { relativeNotificationTime } from '../lib/timestamp';

export interface NotificationRowProps {
  readonly group: NotificationGroup;
  readonly projectId: string | undefined;
  /** `panel` is the bell's list; `page` is the full page, which also selects rows. */
  readonly context: 'panel' | 'page';
  /** Called when the row is opened, so the bell can close. */
  readonly onOpen?: (() => void) | undefined;
  readonly onMarkError?: ((message: string) => void) | undefined;
  readonly selected?: boolean;
  readonly onSelectChange?: ((id: string) => void) | undefined;
  readonly highlighted?: boolean;
}

const SEVERITY_ICON: Readonly<Record<NotificationSeverity, typeof ErrorOutlined>> = {
  critical: ErrorOutlined,
  warning: WarningAmber,
  info: InfoOutlined,
  success: CheckCircleOutlined,
};

function severityColor(theme: Theme, severity: NotificationSeverity): string {
  if (severity === 'critical') return theme.vars.palette.role.danger;
  if (severity === 'warning') return theme.vars.palette.role.warning;
  if (severity === 'success') return theme.vars.palette.role.success;
  return theme.vars.palette.role.textMuted;
}

function hrefOf(target: NotificationTarget): string {
  return target.kind === 'app' ? `${notificationBaseUrl()}${target.path}` : target.href;
}

function isPlainLeftClick(event: MouseEvent): boolean {
  return event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey;
}

function timeText(group: NotificationGroup): string {
  const time = relativeNotificationTime(group.latest.createdAt, i18n.language);
  return group.count > 1
    ? t('notifications.row.repeated', '{{count}} times · last {{time}}', { count: group.count, time })
    : time;
}

/**
 * One notification, or a group of equal ones. Nothing here changes size or
 * appears on hover or focus: the action is a visible link whose hit area is
 * the whole row, the read button has its own reserved column, and the unread
 * mark is a dot, a bold title and text for a screen reader (never colour alone).
 */
export function NotificationRow(props: NotificationRowProps): ReactElement {
  const { group, projectId, context, onOpen, onMarkError, selected = false, onSelectChange, highlighted = false } = props;
  const navigate = useNavigate();
  const markSeen = useBulkMarkSeenNotifications();
  const info = describeNotification(group.latest);
  const unread = !group.isSeen;
  const Icon = SEVERITY_ICON[info.severity];
  const rowRef = useRef<HTMLLIElement | null>(null);

  useEffect(() => {
    if (highlighted) rowRef.current?.scrollIntoView?.({ block: 'center' });
  }, [highlighted]);

  const mark = useCallback(
    (isSeen: boolean) => {
      if (projectId === undefined) return;
      void (isSeen ? idsToMarkRead(projectId, group) : Promise.resolve(group.ids)).then((ids) => {
        markSeen.mutate({ projectId, ids, isSeen }, { onError: (error) => onMarkError?.(notificationErrorMessage(error)) });
      });
    },
    [projectId, group, markSeen, onMarkError],
  );

  const open = useCallback(
    (event: MouseEvent<HTMLAnchorElement>) => {
      if (isPlainLeftClick(event) && info.target?.kind === 'app') {
        event.preventDefault();
        void navigate({ href: info.target.path });
      }
      if (unread) mark(true);
      onOpen?.();
    },
    [info.target, navigate, unread, mark, onOpen],
  );

  const markLabel = unread ? t('notifications.listItem.markAsRead', 'Mark as read') : t('notifications.listItem.markAsUnread', 'Mark as unread');
  const MarkIcon = unread ? MarkReadIcon : MarkUnreadIcon;
  const showSelect = context === 'page' && onSelectChange !== undefined;

  return (
    <Box
      component="li"
      ref={rowRef}
      data-testid="notification-row"
      data-unread={unread ? 'true' : 'false'}
      data-highlighted={highlighted ? 'true' : undefined}
      sx={(theme: Theme) => ({
        position: 'relative',
        display: 'grid',
        gridTemplateColumns: `${showSelect ? '2rem ' : ''}0.5rem 1.5rem minmax(0, 1fr) 2.25rem`,
        columnGap: 1,
        alignItems: 'start',
        listStyle: 'none',
        px: 1.5,
        py: 1.5,
        borderBottom: `1px solid ${theme.vars.palette.role.border}`,
        backgroundColor: highlighted || selected ? theme.vars.palette.role.selected : 'transparent',
        '&:hover': { backgroundColor: theme.vars.palette.role.hover },
        '&:has(a:focus-visible)': { outline: `2px solid ${theme.vars.palette.role.primaryText}`, outlineOffset: -2 },
      })}
    >
      {showSelect && (
        <Box sx={{ position: 'relative', zIndex: 1, mt: -0.5 }}>
          <BaseCheckbox
            size="small"
            checked={selected}
            onChange={() => onSelectChange(group.latest.id)}
            slotProps={{ input: { 'data-testid': `notification-checkbox-${group.latest.id}` } as never }}
            aria-label={t('notifications.row.select', 'Select this notification')}
          />
        </Box>
      )}
      <Box
        aria-hidden
        sx={(theme: Theme) => ({
          width: '0.5rem',
          height: '0.5rem',
          mt: 1,
          borderRadius: theme.vars.shape.radiusPill,
          backgroundColor: unread ? theme.vars.palette.role.primaryText : 'transparent',
        })}
      />
      <Icon aria-hidden sx={(theme: Theme) => ({ width: '1.25rem', height: '1.25rem', mt: 0.5, color: severityColor(theme, info.severity) })} />
      <RowText group={group} info={info} unread={unread} onOpen={open} />
      <Tooltip title={markLabel} placement="top">
        <IconButton
          size="small"
          aria-label={markLabel}
          data-testid="notification-mark-toggle"
          onClick={() => mark(unread)}
          sx={(theme: Theme) => ({ position: 'relative', zIndex: 1, color: theme.vars.palette.role.textMuted, justifySelf: 'end' })}
        >
          <MarkIcon />
        </IconButton>
      </Tooltip>
    </Box>
  );
}

interface RowTextProps {
  readonly group: NotificationGroup;
  readonly info: NotificationDescription;
  readonly unread: boolean;
  readonly onOpen: (event: MouseEvent<HTMLAnchorElement>) => void;
}

function RowText({ group, info, unread, onOpen }: RowTextProps): ReactElement {
  return (
    <Box sx={{ minWidth: 0, display: 'flex', flexDirection: 'column', gap: 0.5 }}>
      <Typography
        variant="labelMedium"
        component="p"
        data-testid="notification-title"
        sx={(theme: Theme) => ({
          color: unread ? theme.vars.palette.role.text : theme.vars.palette.role.textMuted,
          fontWeight: unread ? 700 : 400,
          overflowWrap: 'anywhere',
          display: '-webkit-box',
          WebkitLineClamp: 2,
          WebkitBoxOrient: 'vertical',
          overflow: 'hidden',
        })}
      >
        {unread && <Box component="span" sx={visuallyHidden}>{t('notifications.row.unread', 'Unread:')} </Box>}
        {info.title}
      </Typography>
      {info.detail !== undefined && (
        <Typography
          variant="bodySmall"
          component="p"
          sx={(theme: Theme) => ({
            color: theme.vars.palette.role.textMuted,
            overflowWrap: 'anywhere',
            display: '-webkit-box',
            WebkitLineClamp: 2,
            WebkitBoxOrient: 'vertical',
            overflow: 'hidden',
          })}
        >
          {info.detail}
        </Typography>
      )}
      <Box sx={{ display: 'flex', flexWrap: 'wrap', alignItems: 'baseline', columnGap: 1, rowGap: 0 }}>
        <Typography
          variant="bodySmall"
          component="span"
          sx={(theme: Theme) => ({ color: severityColor(theme, info.severity), fontWeight: 600 })}
        >
          {info.severityLabel}
        </Typography>
        <Typography variant="bodySmall" component="span" data-testid="notification-time" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
          {timeText(group)}
        </Typography>
        {info.target !== null && info.actionLabel !== undefined && (
          <Link
            href={hrefOf(info.target)}
            onClick={onOpen}
            variant="bodySmall"
            underline="always"
            data-testid="notification-action"
            sx={(theme: Theme) => ({
              color: theme.vars.palette.role.primaryText,
              '&::after': { content: '""', position: 'absolute', inset: 0 },
              '&:focus-visible': { outline: 'none' },
            })}
          >
            {info.actionLabel}
          </Link>
        )}
      </Box>
    </Box>
  );
}
