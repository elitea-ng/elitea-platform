/**
 * One watched agent: its name, mode, status, score and the last scores, and,
 * for a person who may manage the list, the mode choice and the remove
 * button. Figures and codes only: nothing here is the text of a chat.
 */
import type { ReactNode } from 'react';

import PlayArrowIcon from '@mui/icons-material/PlayArrowOutlined';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import MenuItem from '@mui/material/MenuItem';
import Select from '@mui/material/Select';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { MonitoringAgent } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { StatusChip, type StatusTone } from '@/shared/ui/status-chip';

import { lastRunLabel, scoreChange, statusReason } from '../lib/figures';
import { MONITORING_MODES, modeLabel, reasonLabel, statusLabel, type MonitoringMode, type MonitoringStatus } from '../lib/monitoring';
import { MonitoringRowMenu } from './MonitoringRowMenu';
import { MonitoringSparkline } from './MonitoringSparkline';

const STATUS_TONE: Record<MonitoringStatus, StatusTone> = { passed: 'success', warning: 'warning', failed: 'danger', not_evaluated: 'neutral' };

export interface MonitoringAgentRowProps {
  readonly agent: MonitoringAgent;
  readonly canManage: boolean;
  readonly busy: boolean;
  readonly onMode: (mode: MonitoringMode) => void;
  readonly onRemove: () => void;
  readonly onRun: () => void;
  readonly onOpenAgent: (() => void) | undefined;
  readonly onOpenRun: () => void;
}

function NameCell({ agent }: { readonly agent: MonitoringAgent }): ReactNode {
  const id = agent.application_id;
  const reason = statusReason(agent);
  return (
    <Box sx={nameSx}>
      <Typography variant="labelMedium" noWrap title={agent.name}>
        {agent.name}
      </Typography>
      {reason === undefined ? null : (
        <Typography variant="bodySmall" color="role.textMuted" data-testid={`agent-monitoring-reason-${id}`}>
          {reason}
        </Typography>
      )}
      {agent.status !== 'not_evaluated' && agent.fallback === 'live' ? (
        <Typography variant="bodySmall" color="role.textMuted" data-testid={`agent-monitoring-fallback-${id}`}>
          {t('features.agentMonitoring.row.usedLiveCheck', 'The last run used the Live health check: {{reason}}', { reason: reasonLabel(agent.reason) })}
        </Typography>
      ) : null}
    </Box>
  );
}

function ModeCell({ agent, canManage, busy, onMode }: Pick<MonitoringAgentRowProps, 'agent' | 'canManage' | 'busy' | 'onMode'>): ReactNode {
  if (!canManage) return <Typography variant="bodyMedium">{modeLabel(agent.mode)}</Typography>;
  return (
    <Select<MonitoringMode>
      size="small"
      value={agent.mode}
      disabled={busy}
      onChange={(event) => onMode(event.target.value)}
      inputProps={{
        'aria-label': t('features.agentMonitoring.row.modeOf', 'Mode of {{name}}', { name: agent.name }),
        'data-testid': `agent-monitoring-mode-${agent.application_id}`,
      }}
    >
      {MONITORING_MODES.map((mode) => (
        <MenuItem key={mode} value={mode}>
          {modeLabel(mode)}
        </MenuItem>
      ))}
    </Select>
  );
}

function ScoreCell({ agent }: { readonly agent: MonitoringAgent }): ReactNode {
  const id = agent.application_id;
  const change = scoreChange(agent);
  return (
    <Box>
      <Box sx={scoreSx}>
        <Typography variant="labelMedium" data-testid={`agent-monitoring-score-${id}`}>
          {agent.score === null ? '–' : Math.round(agent.score)}
        </Typography>
        <MonitoringSparkline points={agent.trend} data-testid={`agent-monitoring-trend-${id}`} />
      </Box>
      {change === undefined ? null : (
        <Typography variant="bodySmall" color="role.textMuted" data-testid={`agent-monitoring-change-${id}`}>
          {change.label}
        </Typography>
      )}
    </Box>
  );
}

function LastRunCell({ agent }: { readonly agent: MonitoringAgent }): ReactNode {
  if (agent.last_run_at === null) return <span />;
  return (
    <Box data-testid={`agent-monitoring-last-${agent.application_id}`}>
      <Typography variant="bodySmall" component="p">
        {lastRunLabel(agent)}
      </Typography>
      <Typography variant="bodySmall" component="p" color="role.textMuted">
        {new Date(agent.last_run_at).toLocaleString()}
      </Typography>
    </Box>
  );
}

export function MonitoringAgentRow(props: MonitoringAgentRowProps): ReactNode {
  const { agent, canManage, busy, onMode, onRemove, onRun, onOpenAgent, onOpenRun } = props;
  const id = agent.application_id;
  return (
    <Box sx={rowSx} data-testid={`agent-monitoring-row-${id}`}>
      <NameCell agent={agent} />
      <Box>
        <StatusChip variant="chip" tone={STATUS_TONE[agent.status]} label={statusLabel(agent.status)} data-testid={`agent-monitoring-status-${id}`} />
      </Box>
      <ScoreCell agent={agent} />
      <ModeCell agent={agent} canManage={canManage} busy={busy} onMode={onMode} />
      <LastRunCell agent={agent} />
      <Box sx={actionsSx}>
        {canManage ? (
          <IconButton
            size="small"
            disabled={busy}
            onClick={onRun}
            aria-label={t('features.agentMonitoring.row.runNow', 'Run monitoring for {{name}} now', { name: agent.name })}
            data-testid={`agent-monitoring-run-${id}`}
          >
            <PlayArrowIcon fontSize="small" />
          </IconButton>
        ) : null}
        <MonitoringRowMenu agent={agent} onOpenAgent={onOpenAgent} onOpenRun={onOpenRun} onRemove={canManage ? onRemove : undefined} />
      </Box>
    </Box>
  );
}

const rowSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'grid',
  // The settings menu leaves little room below lg: the name takes its own line and the figures wrap under it.
  gridTemplateColumns: 'repeat(3, minmax(0, 1fr))',
  [theme.breakpoints.up('lg')]: {
    gridTemplateColumns: 'minmax(0, 2fr) minmax(0, 1fr) minmax(0, 1.5fr) minmax(0, 1fr) minmax(0, 1.25fr) auto',
  },
  alignItems: 'center',
  gap: theme.spacing(1.5),
  padding: theme.spacing(1, 0),
  borderBottom: `1px solid ${theme.vars.palette.divider}`,
});
const nameSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', minWidth: 0, gridColumn: { xs: '1 / -1', lg: 'auto' } };
const scoreSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1 };
const actionsSx: SxProps<Theme> = { display: 'flex', justifyContent: 'flex-end', gridColumn: { xs: 'span 2', lg: 'auto' } };
