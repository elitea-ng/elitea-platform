/**
 * Console › Kill switch (ADR-0041 decision 1): the active suspensions, Resume,
 * and Suspend for every scope, the platform-wide stop included.
 *
 * A suspension makes admission refuse the runs it covers with
 * `execution_suspended`; agent, project and platform suspensions also cancel
 * the runs in flight (a toolkit type suspension does not); see the embedded
 * docs page Runtime safety, section Suspension and kill switch. The list
 * refreshes every ten seconds, so a stop made by another administrator, by
 * the scheduled self-test or by the agent circuit breaker (ADR-0041 decision
 * 2) shows here without a reload. A breaker row shows its rule, the value it
 * observed and the limit; a system two-person stop needs two different
 * platform administrators (the first Resume records an approval, 202).
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import FormControlLabel from '@mui/material/FormControlLabel';
import LinearProgress from '@mui/material/LinearProgress';
import Switch from '@mui/material/Switch';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { describeSuspensionError } from '@/features/kill-switch';
import { t } from '@/shared/i18n';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { AdminViewOnlyNotice, AdminWritable } from './AdminWritable';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminWritable } from './adminWriteAccess';
import { AdminSuspendDialog, PLATFORM_STOP_CONFIRMATION } from './AdminSuspendDialog';
import { KillSwitchTable } from './KillSwitchTable';
import { useAdminDangerousConfirm } from './useAdminDangerousConfirm';
import { useAdminSuspensions, useCreateAdminSuspension, useResumeAdminSuspension } from './api/adminKillSwitchApi';

export interface AdminKillSwitchProps {
  /** The auto-refresh interval in milliseconds, or false for none (tests). */
  readonly refetchInterval?: number | false;
}

export function AdminKillSwitch(props: AdminKillSwitchProps = {}): ReactNode {
  return (
    <AdminWritable itemId={ADMIN_ITEM.killSwitch}>
      <KillSwitchPage {...props} />
    </AdminWritable>
  );
}

function KillSwitchPage(props: AdminKillSwitchProps): ReactNode {
  const [showHistory, setShowHistory] = useState(false);
  const [dialogKey, setDialogKey] = useState(0);
  const [dialogOpen, setDialogOpen] = useState(false);
  const [error, setError] = useState<string>();
  const [info, setInfo] = useState<string>();
  const list = useAdminSuspensions(!showHistory, props.refetchInterval ?? 10_000);
  const access = useAdminWritable(ADMIN_ITEM.killSwitch);
  const create = access.guard(useCreateAdminSuspension());
  const resume = access.guard(useResumeAdminSuspension());
  const confirm = useAdminDangerousConfirm();
  const rows = list.data ?? [];

  const closeDialog = (): void => {
    setDialogOpen(false);
    setDialogKey((key) => key + 1);
    create.reset();
  };

  return (
    <DrawerPage sx={{ padding: '1rem 1.5rem' }}>
      <Typography variant="headingLarge" component="h1" sx={titleSx}>
        {t('pages.admin.killSwitch.title', 'Kill switch')}
      </Typography>
      <Typography variant="bodyMedium" color="text.secondary" sx={subtitleSx}>
        {t(
          'pages.admin.killSwitch.subtitle',
          'Stop an agent, a project, a toolkit type or the whole platform. New runs are refused until a suspension is resumed. Agent, project and platform suspensions also cancel the runs in flight; a toolkit type suspension does not.',
        )}
      </Typography>

      <AdminViewOnlyNotice />

      <Box sx={toolbarSx}>
        <Button
          color="error"
          variant="contained"
          data-testid="kill-switch-open"
          disabled={!access.writable}
          onClick={() => setDialogOpen(true)}
        >
          {t('pages.admin.killSwitch.suspend', 'Suspend')}
        </Button>
        <FormControlLabel
          control={<Switch checked={showHistory} onChange={(event) => setShowHistory(event.target.checked)} />}
          label={t('pages.admin.killSwitch.showHistory', 'Show resumed suspensions')}
        />
      </Box>

      {list.isFetching && <LinearProgress data-testid="kill-switch-loading" />}
      {error !== undefined && (
        <Alert severity="error" onClose={() => setError(undefined)}>
          {error}
        </Alert>
      )}
      {info !== undefined && (
        <Alert severity="info" data-testid="kill-switch-info" onClose={() => setInfo(undefined)}>
          {info}
        </Alert>
      )}

      <KillSwitchTable
        rows={rows}
        isLoading={list.isLoading}
        error={
          list.isError
            ? {
                message: t('pages.admin.killSwitch.loadError', 'Could not read the suspensions.'),
                onRetry: () => void list.refetch(),
              }
            : undefined
        }
        canResume={access.writable && !resume.isPending}
        onResume={(row) =>
          resume.mutate(
            { id: row.id, reason: '' },
            {
              onSuccess: (outcome) =>
                setInfo(
                  outcome.approvalRecorded
                    ? t(
                        'pages.admin.killSwitch.approvalRecorded',
                        'Your approval is recorded. A different platform administrator must resume this suspension.',
                      )
                    : undefined,
                ),
              onError: (failure) => setError(describeSuspensionError(failure)),
            },
          )
        }
      />

      <AdminSuspendDialog
        key={dialogKey}
        open={dialogOpen}
        pending={create.isPending}
        error={create.isError ? describeSuspensionError(create.error) : undefined}
        onClose={closeDialog}
        onSubmit={(body) => {
          if (body.scope !== 'platform') {
            create.mutate({ body }, { onSuccess: closeDialog });
            return;
          }
          confirm.ask({
            action: 'POST /api/v2/console/execution_suspensions platform',
            title: t('pages.admin.killSwitch.platformTitle', 'Stop the whole platform'),
            change: t(
              'pages.admin.killSwitch.platformWarningBody',
              'This stops every run on the platform and cancels every run in flight.',
            ),
            reach: { count: undefined, unit: 'projects' },
            target: PLATFORM_STOP_CONFIRMATION,
            confirmLabel: t('pages.admin.killSwitch.suspendConfirm', 'Suspend'),
            run: (reason) => create.mutate({ body, reason }, { onSuccess: closeDialog }),
          });
        }}
      />
      {confirm.dialog}
    </DrawerPage>
  );
}

const titleSx: SxProps<Theme> = (theme) => ({ marginBottom: theme.spacing(0.5) });
const subtitleSx: SxProps<Theme> = (theme) => ({ marginBottom: theme.spacing(2) });
const toolbarSx: SxProps<Theme> = (theme) => ({
  display: 'flex',
  alignItems: 'center',
  gap: theme.spacing(2),
  marginBottom: theme.spacing(2),
});
