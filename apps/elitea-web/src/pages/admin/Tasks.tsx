/**
 * Console › Tasks — what is running on this platform, and the stop button.
 *
 * Reference (read-only): `frontends/admin_ui/frontend/src/pages/
 * SchedulesTasksPage/TasksTab.jsx` + `TasksTable.jsx`. Its column set (Task,
 * Task ID, User, Started, Status, actions), its status chips and its polling
 * are reproduced.
 *
 * ## Why this page exists next to Schedules & Tasks, rather than inside it
 *
 * The reference page's "Tasks" tab read a plugin runtime's in-process task
 * registry, which this platform does not have and is not going to, so that tab
 * is not ported (`SchedulesTasks.tsx`'s header). This page answers the QUESTION
 * that tab asked, from this platform's own tables — a different subject with a
 * different route, so it gets its own nav entry.
 *
 * ## Three differences from the reference
 *
 *  1. A KIND filter. The reference had one kind of task, so it had nothing to
 *     filter; here a row can be an index run, an agent turn, a toolkit tool
 *     call, a scheduled occurrence or an evaluation run.
 *  2. The cancel is offered PER ROW, from the server's own `cancellable` flag.
 *     The reference offered Stop on every row and let the server refuse. A
 *     control that answers 409 most of the time teaches an operator to ignore
 *     it.
 *  3. The poll is 10 seconds, not the reference's 5. The union is a heavier
 *     read than one in-process dict, and ten seconds is still well inside the
 *     window in which an operator watching a job notices it change.
 *
 * ## What is NOT here
 *
 * No start, and no log tail. Both are Arbiter operations on a registry of
 * plugin-declared maintenance tasks: there is nothing to start, and a job's
 * output is its own artefact rather than a task-node log stream.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';
import LinearProgress from '@mui/material/LinearProgress';
import MenuItem from '@mui/material/MenuItem';
import Select from '@mui/material/Select';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { useItemTabs } from './AdminItemTabs';
import { AdminPager } from './AdminPager';
import { AdminToolbar } from './AdminToolbar';
import { AdminViewOnlyNotice, AdminWritable } from './AdminWritable';
import { ADMIN_ACTION, ADMIN_ITEM } from './adminItemIds';
import { useAdminActionControl } from './adminWriteAccess';
import { AdminTasksTable } from './AdminTasksTable';
import { TASK_KINDS, type AdminTaskRow } from './api/adminTasksApi';
import { TASK_STATUSES, useAdminTasksPage } from './useAdminTasksPage';

const KIND_LABELS: Readonly<Record<string, () => string>> = {
  index: () => t('pages.admin.tasks.kind.index', 'index'),
  agent: () => t('pages.admin.tasks.kind.agent', 'agent'),
  toolkit: () => t('pages.admin.tasks.kind.toolkit', 'toolkit'),
  execution: () => t('pages.admin.tasks.kind.execution', 'execution'),
  schedule: () => t('pages.admin.tasks.kind.schedule', 'schedule'),
  eval: () => t('pages.admin.tasks.kind.eval', 'eval'),
};

function kindLabel(kind: string): string {
  return Object.hasOwn(KIND_LABELS, kind) ? (KIND_LABELS[kind]?.() ?? kind) : kind;
}

export interface AdminTasksProps {
  /**
   * The auto-refresh interval, in milliseconds, or `false` for no poll.
   *
   * The route passes nothing and gets the ten-second default. It is a PROP
   * rather than a constant so a test can turn the timer off: a 10-second timer
   * inside jsdom either makes the suite slow or makes it flaky, and the
   * alternative — mocking the hook — is the substitution R-M1 forbids, because
   * a test that replaces the hook stops proving the page is wired to it.
   */
  readonly refetchInterval?: number | false;
}

export function AdminTasks(props: AdminTasksProps = {}): ReactNode {
  return (
    <AdminWritable itemId={ADMIN_ITEM.schedulesTasks}>
      <TasksPage {...props} />
    </AdminWritable>
  );
}

function TasksPage(props: AdminTasksProps): ReactNode {
  const page = useAdminTasksPage(props.refetchInterval);
  const writeControl = useAdminActionControl(ADMIN_ACTION.operationsManage);
  const itemTabs = useItemTabs();
  const [pendingCancel, setPendingCancel] = useState<AdminTaskRow>();

  return (
    <DrawerPage sx={{ padding: '1rem 1.5rem', gap: '0.75rem' }}>
      <Typography variant="headingLarge" component="h1" sx={titleSx}>
        {t('pages.admin.tasks.title', 'Tasks')}
      </Typography>
      <Typography variant="bodyMedium" color="text.secondary" sx={subtitleSx}>
        {t(
          'pages.admin.tasks.subtitle',
          'Background jobs running on this platform. The list refreshes every ten seconds.',
        )}
      </Typography>

      {itemTabs}

      <AdminViewOnlyNotice />

      <AdminToolbar
        filters={
          <>
            <Select
              size="small"
              displayEmpty
              value={page.kind}
              inputProps={{ 'aria-label': 'Kind' }}
              onChange={(event) => page.setKind(event.target.value)}
            >
              <MenuItem value="">{t('pages.admin.tasks.filter.allKinds', 'All kinds')}</MenuItem>
              {TASK_KINDS.map((kind) => (
                <MenuItem key={kind} value={kind}>
                  {kindLabel(kind)}
                </MenuItem>
              ))}
            </Select>
            <Select
              size="small"
              displayEmpty
              value={page.status}
              inputProps={{ 'aria-label': 'Status' }}
              onChange={(event) => page.setStatus(event.target.value)}
            >
              <MenuItem value="">{t('pages.admin.tasks.filter.allStatuses', 'All statuses')}</MenuItem>
              {TASK_STATUSES.map((status) => (
                <MenuItem key={status} value={status}>
                  {status}
                </MenuItem>
              ))}
            </Select>
          </>
        }
      />

      {page.isFetching && <LinearProgress data-testid="admin-tasks-loading" />}

      {page.unavailableReason !== undefined && (
        <Alert severity="warning" data-testid="admin-tasks-unavailable">
          {page.unavailableReason}
        </Alert>
      )}

      {page.errorMessage !== undefined && (
        <Alert severity="error" data-testid="admin-tasks-error">
          {page.errorMessage}
        </Alert>
      )}

      {/* The server's own words about its scan window, not a guess. A capped
          list that presents itself as the whole history is how an operator
          concludes a job is not running because they could not see it. */}
      {page.truncated && (
        <Alert severity="info" data-testid="admin-tasks-truncated">
          {t(
            'pages.admin.tasks.truncated',
            'Only the most recent jobs are listed. Narrow the filters to reach older ones.',
          )}
        </Alert>
      )}

      {page.unavailableReason === undefined && (
        <AdminTasksTable
          rows={page.rows}
          isCancelling={page.isCancelling}
          cancelDisabled={writeControl.disabled}
          onCancel={setPendingCancel}
        />
      )}

      <Box sx={pagerSx}>
        <Typography variant="bodySmall" color="text.secondary" data-testid="admin-tasks-count">
          {t('pages.admin.tasks.count', 'Jobs')}
          {`: ${page.total}`}
        </Typography>
        <AdminPager
          offset={page.offset}
          pageSize={page.pageSize}
          shown={page.rows.length}
          total={page.total}
          onOffset={page.setOffset}
          onPageSize={page.setPageSize}
          testId="admin-tasks-pager"
        />
      </Box>

      <Dialog open={pendingCancel !== undefined} onClose={() => setPendingCancel(undefined)}>
        <DialogTitle>{t('pages.admin.tasks.cancelTitle', 'Stop this job?')}</DialogTitle>
        <DialogContent>
          {t('pages.admin.tasks.cancelDescription', 'The job is asked to stop. Work it has already done is kept.')}
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setPendingCancel(undefined)}>{t('common.cancel', 'Cancel')}</Button>
          <Button
            color="error"
            variant="contained"
            disabled={writeControl.disabled}
            onClick={() => {
              if (pendingCancel === undefined) return;
              page.cancel(pendingCancel);
              setPendingCancel(undefined);
            }}
          >
            {t('pages.admin.tasks.cancelConfirm', 'Stop job')}
          </Button>
        </DialogActions>
      </Dialog>
    </DrawerPage>
  );
}

const titleSx: SxProps<Theme> = (theme) => ({ marginBottom: theme.spacing(0.5) });
const subtitleSx: SxProps<Theme> = (theme) => ({ marginBottom: theme.spacing(2) });
const pagerSx: SxProps<Theme> = (theme) => ({
  display: 'flex',
  alignItems: 'center',
  gap: theme.spacing(1.5),
  marginTop: theme.spacing(2),
});
