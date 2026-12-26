/**
 * Settings › Monitoring (ADR-0040 Amendment 1, issue 4129): the agents the
 * project watches and how each stands. A project admin adds, changes and
 * removes; an editor reads. The server decides who may do which (`can_manage`
 * comes from it, and every write is refused to an editor there too), and
 * whether chat history may be read at all (`consent`): the panel only says so.
 *
 * The list holds figures and codes. No chat text reaches this page.
 */
import type { ReactNode } from 'react';
import { useEffect, useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { MonitoringAgent, MonitoringOverview } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { monitoringError, reasonLabel, runStartedMessage, type MonitoringMode } from '../lib/monitoring';
import { useMonitoringActions, useMonitoringOverview } from '../model/useAgentMonitoring';
import { MonitoringAgentRow } from './MonitoringAgentRow';
import { MonitoringManageDialog, type WatchListChange } from './MonitoringManageDialog';
import { MonitoringRunDetailDialog } from './MonitoringRunDetailDialog';
import { MonitoringRunDialog } from './MonitoringRunDialog';
import { MonitoringTiles } from './MonitoringTiles';
import { type AgentId } from '@elitea/client-core/ids';

export interface MonitoringPanelProps {
  readonly projectId: string;
  /** May open the masked reading of a judged turn (the analyze permission). */
  readonly canReadTurns?: boolean;
  readonly onOpenAgent?: ((applicationId: AgentId) => void) | undefined;
  /** Opens the evaluation start of an agent's version. Absent without the permission to start a run. */
  readonly onEvaluateVersion?: ((applicationId: AgentId, versionId: string) => void) | undefined;
}

const DEFAULT_MODE: MonitoringMode = 'live';
const FOLLOW_FOR_MS = 60_000;

/** A run accepted a moment ago is followed for a while, then the list is left alone. */
function useFollowing(): readonly [boolean, (on: boolean) => void] {
  const [following, setFollowing] = useState(false);
  useEffect(() => {
    if (!following) return undefined;
    const stop = setTimeout(() => setFollowing(false), FOLLOW_FOR_MS);
    return () => clearTimeout(stop);
  }, [following]);
  return [following, setFollowing];
}

interface MonitoringNoticesProps {
  /** Set (possibly empty) when the consent is not active. */
  readonly inactiveReason: string | undefined;
  readonly refusal: string | undefined;
  readonly started: string | undefined;
}

function MonitoringNotices({ inactiveReason, refusal, started }: MonitoringNoticesProps): ReactNode {
  return (
    <>
      {inactiveReason === undefined ? null : (
        <Alert severity="info" data-testid="agent-monitoring-inactive">
          {reasonLabel(inactiveReason === '' ? undefined : inactiveReason)}
        </Alert>
      )}
      {refusal === undefined ? null : (
        <Alert severity="error" role="alert" data-testid="agent-monitoring-refusal">
          {refusal}
        </Alert>
      )}
      {started === undefined ? null : (
        <Alert severity="info" data-testid="agent-monitoring-run-result">
          {started}
        </Alert>
      )}
    </>
  );
}

/** The dialog that is open over the list; one at a time. */
type OpenDialog =
  | { readonly kind: 'manage' }
  | { readonly kind: 'confirm'; readonly agent: MonitoringAgent }
  | { readonly kind: 'run'; readonly agent: MonitoringAgent; readonly runId: string };

/** The writes of the list, with the one refusal or notice they leave on the page. */
function useWatchList(projectId: string, onRunStarted: () => void) {
  const { watch, unwatch, run } = useMonitoringActions(projectId);
  const [refusal, setRefusal] = useState<string | undefined>(undefined);
  const [started, setStarted] = useState<string | undefined>(undefined);
  const settle = (error: unknown): void => setRefusal(monitoringError(error));
  const setMode = (applicationId: AgentId, mode: MonitoringMode): void => {
    setRefusal(undefined);
    watch.mutate({ applicationId, body: { mode } }, { onError: settle });
  };
  const remove = (applicationId: AgentId): void => {
    setRefusal(undefined);
    unwatch.mutate(applicationId, { onError: settle });
  };
  /** Removes first, so that a full list has room for what is added. Stops at the first refusal. */
  const save = async (change: WatchListChange): Promise<void> => {
    setRefusal(undefined);
    try {
      for (const id of change.removed) await unwatch.mutateAsync(id);
      for (const id of change.added) await watch.mutateAsync({ applicationId: id, body: { mode: DEFAULT_MODE } });
    } catch (error) {
      settle(error);
    }
  };
  const runNow = (agent: MonitoringAgent): void => {
    setRefusal(undefined);
    setStarted(undefined);
    run.mutate(agent.application_id, {
      onSuccess: () => {
        setStarted(runStartedMessage(agent.name));
        onRunStarted();
      },
      onError: settle,
    });
  };
  return { busy: watch.isPending || unwatch.isPending || run.isPending, refusal, started, setMode, remove, save, runNow };
}

function ListHeader({ data, busy, onManage }: { readonly data: MonitoringOverview; readonly busy: boolean; readonly onManage: () => void }): ReactNode {
  return (
    <Box sx={headerSx}>
      <Typography variant="bodySmall" color="role.textMuted" data-testid="agent-monitoring-count">
        {t('features.agentMonitoring.count', '{{count}} of {{max}} agents watched', { count: data.agents.length, max: data.watched_limit })}
      </Typography>
      {data.can_manage ? (
        <BaseBtn variant="contained" disabled={busy} onClick={onManage} data-testid="agent-monitoring-manage">
          {t('features.agentMonitoring.manage.title', 'Manage agents')}
        </BaseBtn>
      ) : (
        <Typography variant="bodySmall" color="role.textMuted" data-testid="agent-monitoring-readonly">
          {t('features.agentMonitoring.readOnly', 'Only a project admin changes this list.')}
        </Typography>
      )}
    </Box>
  );
}

interface ListDialogsProps {
  readonly projectId: string;
  readonly data: MonitoringOverview;
  readonly dialog: OpenDialog | undefined;
  readonly list: ReturnType<typeof useWatchList>;
  readonly canReadTurns: boolean;
  readonly onEvaluateVersion: ((applicationId: AgentId, versionId: string) => void) | undefined;
  readonly onClose: () => void;
}

function ListDialogs({ projectId, data, dialog, list, canReadTurns, onEvaluateVersion, onClose }: ListDialogsProps): ReactNode {
  return (
    <>
      <MonitoringRunDialog
        agentName={dialog?.kind === 'confirm' ? dialog.agent.name : undefined}
        onCancel={onClose}
        onConfirm={() => {
          onClose();
          if (dialog?.kind === 'confirm') list.runNow(dialog.agent);
        }}
      />
      {dialog?.kind === 'manage' ? (
        <MonitoringManageDialog
          projectId={projectId}
          watched={data.agents}
          limit={data.watched_limit}
          saving={list.busy}
          onSave={(change) => void list.save(change).then(onClose)}
          onClose={onClose}
        />
      ) : null}
      {dialog?.kind === 'run' ? (
        <MonitoringRunDetailDialog
          projectId={projectId}
          applicationId={dialog.agent.application_id}
          agentName={dialog.agent.name}
          runId={dialog.runId}
          latestRunId={dialog.agent.last_run_id}
          canReadTurns={canReadTurns}
          onEvaluateVersion={onEvaluateVersion === undefined ? undefined : (versionId) => onEvaluateVersion(dialog.agent.application_id, versionId)}
          onClose={onClose}
        />
      ) : null}
    </>
  );
}

export function MonitoringPanel({ projectId, canReadTurns = false, onOpenAgent, onEvaluateVersion }: MonitoringPanelProps): ReactNode {
  const [following, setFollowing] = useFollowing();
  const overview = useMonitoringOverview(projectId, true, following);
  const list = useWatchList(projectId, () => setFollowing(true));
  const [dialog, setDialog] = useState<OpenDialog | undefined>(undefined);
  const close = (): void => setDialog(undefined);

  if (overview.isPending) return <LinearProgress data-testid="agent-monitoring-loading" />;
  if (overview.isError) {
    return (
      <Alert severity="error" data-testid="agent-monitoring-error">
        {t('features.agentMonitoring.error.load', 'The monitoring list could not be loaded.')}
      </Alert>
    );
  }
  const data = overview.data;
  const openRun = (agent: MonitoringAgent): void => {
    if (agent.last_run_id !== null) setDialog({ kind: 'run', agent, runId: agent.last_run_id });
  };

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="agent-monitoring-panel">
      <MonitoringNotices inactiveReason={data.consent.active ? undefined : (data.consent.inactive_reason ?? '')} refusal={list.refusal} started={list.started} />
      <MonitoringTiles agents={data.agents} />
      <ListHeader data={data} busy={list.busy} onManage={() => setDialog({ kind: 'manage' })} />
      {data.agents.some((agent) => agent.mode !== 'history') ? (
        <Typography variant="bodySmall" color="role.textMuted" data-testid="agent-monitoring-live-note">
          {t(
            'features.agentMonitoring.live.note',
            "A Live check asks the agent a few questions as one model call from its instructions, without its tools. A pass does not show that its tools, toolkits or knowledge sources work.",
          )}
        </Typography>
      ) : null}
      {data.agents.length === 0 ? (
        <Typography component="output" variant="bodyMedium" data-testid="agent-monitoring-empty">
          {t('features.agentMonitoring.empty', 'No agent is watched yet.')}
        </Typography>
      ) : (
        <Box>
          {data.agents.map((agent) => (
            <MonitoringAgentRow
              key={agent.application_id}
              agent={agent}
              canManage={data.can_manage}
              busy={list.busy}
              onMode={(mode) => list.setMode(agent.application_id, mode)}
              onRemove={() => list.remove(agent.application_id)}
              onRun={() => setDialog({ kind: 'confirm', agent })}
              onOpenAgent={onOpenAgent === undefined ? undefined : () => onOpenAgent(agent.application_id)}
              onOpenRun={() => openRun(agent)}
            />
          ))}
        </Box>
      )}
      <ListDialogs projectId={projectId} data={data} dialog={dialog} list={list} canReadTurns={canReadTurns} onEvaluateVersion={onEvaluateVersion} onClose={close} />
    </Box>
  );
}

const headerSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', alignItems: 'center', justifyContent: 'space-between', gap: 1 };
