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

import type { Application, MonitoringAgent } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { monitoringError, reasonLabel, runStartedMessage, type MonitoringMode } from '../lib/monitoring';
import { useMonitoringActions, useMonitoringOverview } from '../model/useAgentMonitoring';
import { MonitoringAgentPicker } from './MonitoringAgentPicker';
import { MonitoringAgentRow } from './MonitoringAgentRow';
import { MonitoringRunDialog } from './MonitoringRunDialog';

export interface MonitoringPanelProps {
  readonly projectId: string;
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

export function MonitoringPanel({ projectId }: MonitoringPanelProps): ReactNode {
  const [following, setFollowing] = useFollowing();
  const overview = useMonitoringOverview(projectId, true, following);
  const { watch, unwatch, run } = useMonitoringActions(projectId);
  const [refusal, setRefusal] = useState<string | undefined>(undefined);
  const [started, setStarted] = useState<string | undefined>(undefined);
  const [confirming, setConfirming] = useState<MonitoringAgent | undefined>(undefined);

  if (overview.isPending) return <LinearProgress data-testid="agent-monitoring-loading" />;
  if (overview.isError) {
    return (
      <Alert severity="error" data-testid="agent-monitoring-error">
        {t('features.agentMonitoring.error.load', 'The monitoring list could not be loaded.')}
      </Alert>
    );
  }
  const data = overview.data;
  const busy = watch.isPending || unwatch.isPending || run.isPending;
  const full = data.agents.length >= data.watched_limit;
  const settle = (error: unknown): void => setRefusal(monitoringError(error));
  const add = (agent: Application): void => {
    setRefusal(undefined);
    watch.mutate({ applicationId: Number(agent.id), body: { mode: DEFAULT_MODE } }, { onError: settle });
  };
  const change = (applicationId: number, mode: MonitoringMode): void => {
    setRefusal(undefined);
    watch.mutate({ applicationId, body: { mode } }, { onError: settle });
  };
  const runNow = (agent: MonitoringAgent): void => {
    setRefusal(undefined);
    setStarted(undefined);
    run.mutate(agent.application_id, {
      onSuccess: () => {
        setStarted(runStartedMessage(agent.name));
        setFollowing(true);
      },
      onError: settle,
    });
  };
  const remove = (applicationId: number): void => {
    setRefusal(undefined);
    unwatch.mutate(applicationId, { onError: settle });
  };

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="agent-monitoring-panel">
      <MonitoringNotices inactiveReason={data.consent.active ? undefined : (data.consent.inactive_reason ?? "")} refusal={refusal} started={started} />
      {data.can_manage ? (
        <MonitoringAgentPicker
          projectId={projectId}
          watchedIds={new Set(data.agents.map((agent) => agent.application_id))}
          disabled={busy || full}
          onPick={add}
        />
      ) : (
        <Typography variant="bodySmall" color="role.textMuted" data-testid="agent-monitoring-readonly">
          {t('features.agentMonitoring.readOnly', 'Only a project admin changes this list.')}
        </Typography>
      )}
      <Typography variant="bodySmall" color="role.textMuted" data-testid="agent-monitoring-count">
        {t('features.agentMonitoring.count', '{{count}} of {{max}} agents watched', { count: data.agents.length, max: data.watched_limit })}
      </Typography>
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
              busy={busy}
              onMode={(mode) => change(agent.application_id, mode)}
              onRemove={() => remove(agent.application_id)}
              onRun={() => setConfirming(agent)}
            />
          ))}
        </Box>
      )}
      <MonitoringRunDialog
        agentName={confirming?.name}
        onCancel={() => setConfirming(undefined)}
        onConfirm={() => {
          const agent = confirming;
          setConfirming(undefined);
          if (agent !== undefined) runNow(agent);
        }}
      />
    </Box>
  );
}
