/**
 * One monitoring run as figures: the result, and each judged turn by its label
 * and score. The masked reading of a turn is opened one at a time, by a person
 * who holds the analyze permission; the server records every opening and
 * decides whether it is still allowed.
 */
import type { ReactNode } from 'react';
import { useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { MonitoringRunFigures, MonitoringTurnFigure } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';

import { modeLabel, monitoringError, reasonLabel, statusLabel } from '../lib/monitoring';
import { useMonitoringRun, useMonitoringTurn } from '../model/useAgentMonitoring';
import { MonitoringAnalysisSection } from './MonitoringAnalysisSection';
import type { AgentId } from '@elitea/client-core/ids';

export interface MonitoringRunDetailDialogProps {
  readonly projectId: string;
  readonly applicationId: AgentId;
  readonly agentName: string;
  readonly runId: string;
  readonly canReadTurns: boolean;
  /** The agent's newest run (any kind). Analyze with AI is offered on this run only. */
  readonly latestRunId?: string | null | undefined;
  /** Opens the evaluation start for a version; absent without the permission to start a run. */
  readonly onEvaluateVersion?: ((versionId: string) => void) | undefined;
  readonly onClose: () => void;
}

function resultOf(run: MonitoringRunFigures): string {
  if (run.outcome !== undefined) return statusLabel(run.outcome);
  switch (run.status) {
    case 'running':
      return t('features.agentMonitoring.runDetail.running', 'Running');
    case 'cancelled':
      return t('features.agentMonitoring.runDetail.cancelled', 'Stopped');
    case 'errored':
      return t('features.agentMonitoring.runDetail.errored', 'The run ended with an error, so it gives no score.');
    case 'finished':
      return reasonLabel(run.reason);
  }
}

/** The run the dialog shows is the agent's newest one, and it has finished: the only run Analyze with AI is offered on. */
function isLatestFinished(run: MonitoringRunFigures, runId: string, latestRunId: string | null | undefined): boolean {
  return latestRunId === runId && run.status === 'finished';
}

interface TurnProps {
  readonly turn: MonitoringTurnFigure;
  readonly open: boolean;
  /** Absent when the person may not read turns, or no text is kept. */
  readonly onOpen: (() => void) | undefined;
  readonly reading: ReactNode;
}

function Turn({ turn, open, onOpen, reading }: TurnProps): ReactNode {
  return (
    <Box sx={turnSx} data-testid={`agent-monitoring-turn-${turn.id}`}>
      <Box sx={turnRowSx}>
        <Typography variant="labelMedium">{turn.label}</Typography>
        <Typography variant="bodyMedium" sx={{ flex: 1 }}>
          {turn.score === null
            ? t('features.agentMonitoring.runDetail.notScored', 'Not scored')
            : t('features.agentMonitoring.runDetail.score', '{{score}} of 100', { score: Math.round(turn.score) })}
        </Typography>
        {onOpen === undefined || open ? null : (
          <BaseBtn variant="tertiary" onClick={onOpen} data-testid={`agent-monitoring-read-turn-${turn.id}`}>
            {t('features.agentMonitoring.runDetail.read', 'Read the judge\'s note')}
          </BaseBtn>
        )}
      </Box>
      {open ? reading : null}
    </Box>
  );
}

function Reading({ projectId, applicationId, runId, turnId }: { readonly projectId: string; readonly applicationId: AgentId; readonly runId: string; readonly turnId: string }): ReactNode {
  const turn = useMonitoringTurn(projectId, applicationId, runId, turnId);
  if (turn.isPending) return <LinearProgress />;
  if (turn.isError) return <Alert severity="error">{monitoringError(turn.error)}</Alert>;
  return (
    <Typography variant="bodyMedium" sx={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }} data-testid="agent-monitoring-reading">
      {turn.data.rationale}
    </Typography>
  );
}

export function MonitoringRunDetailDialog(props: MonitoringRunDetailDialogProps): ReactNode {
  const { projectId, applicationId, agentName, runId, canReadTurns, latestRunId, onEvaluateVersion, onClose } = props;
  const run = useMonitoringRun(projectId, applicationId, runId);
  const [openTurn, setOpenTurn] = useState<string | undefined>(undefined);
  return (
    <BaseModal
      open
      title={t('features.agentMonitoring.runDetail.title', 'Monitoring run of {{name}}', { name: agentName })}
      onClose={onClose}
      data-testid="agent-monitoring-run-detail"
      actions={{ cancelText: t('features.agentMonitoring.runDetail.close', 'Close') }}
      content={
        <Box sx={bodySx}>
          {run.isPending ? <LinearProgress /> : null}
          {run.isError ? <Alert severity="error">{t('features.agentMonitoring.runDetail.loadError', 'The run could not be loaded.')}</Alert> : null}
          {run.data === undefined ? null : (
            <>
              <Typography variant="bodyMedium" data-testid="agent-monitoring-run-summary">
                {t('features.agentMonitoring.runDetail.summary', '{{mode}}, {{when}}: {{result}}', {
                  mode: modeLabel(run.data.mode),
                  when: new Date(run.data.finished_at ?? run.data.created_at).toLocaleString(),
                  result: resultOf(run.data),
                })}
              </Typography>
              {run.data.turns.length > 0 ? (
                <Typography variant="bodySmall" color="role.textMuted">
                  {t('features.agentMonitoring.runDetail.labels', 'A label such as User 1 belongs to this run only. No link to a person is kept.')}
                </Typography>
              ) : (
                <Typography variant="bodySmall" color="role.textMuted" data-testid="agent-monitoring-run-no-turns">
                  {run.data.mode === 'live' || run.data.fallback === 'live'
                    ? t('features.agentMonitoring.runDetail.live', "A Live check reads no chat. Its questions and answers are in the runs on the agent's Evaluation tab.")
                    : t('features.agentMonitoring.runDetail.noTurns', 'No chat turn was judged in this run.')}
                </Typography>
              )}
              {canReadTurns && run.data.mode !== 'live' && run.data.fallback !== 'live' && run.data.turns.some((turn) => turn.has_text) ? (
                <MonitoringAnalysisSection projectId={projectId} applicationId={applicationId} runId={runId} isLatest={isLatestFinished(run.data, runId, latestRunId)} turns={run.data.turns} onOpenTurn={setOpenTurn} onEvaluateVersion={onEvaluateVersion} />
              ) : null}
              {run.data.turns.map((turn) => (
                <Turn
                  key={turn.id}
                  turn={turn}
                  open={openTurn === turn.id}
                  onOpen={canReadTurns && turn.has_text ? () => setOpenTurn(turn.id) : undefined}
                  reading={<Reading projectId={projectId} applicationId={applicationId} runId={runId} turnId={turn.id} />}
                />
              ))}
            </>
          )}
        </Box>
      }
    />
  );
}

const bodySx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1.5, pt: 2 };
const turnSx: SxProps<Theme> = (theme: Theme) => ({ py: 1, borderTop: `1px solid ${theme.vars.palette.divider}` });
const turnRowSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 2 };
