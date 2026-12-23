/**
 * One watched agent: its name, mode, status, score and the last scores, and,
 * for a person who may manage the list, the mode choice and the remove
 * button. Figures and codes only: nothing here is the text of a chat.
 */
import type { ReactNode } from 'react';

import DeleteOutlineIcon from '@mui/icons-material/DeleteOutlined';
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

import { MONITORING_MODES, modeLabel, reasonLabel, statusLabel, type MonitoringMode, type MonitoringStatus } from '../lib/monitoring';

const STATUS_TONE: Record<MonitoringStatus, StatusTone> = { passed: 'success', warning: 'warning', failed: 'danger', not_evaluated: 'neutral' };

export interface MonitoringAgentRowProps {
  readonly agent: MonitoringAgent;
  readonly canManage: boolean;
  readonly busy: boolean;
  readonly onMode: (mode: MonitoringMode) => void;
  readonly onRemove: () => void;
  readonly onRun: () => void;
}

export function MonitoringAgentRow({ agent, canManage, busy, onMode, onRemove, onRun }: MonitoringAgentRowProps): ReactNode {
  const id = agent.application_id;
  const trend = agent.trend.map((point) => Math.round(point.score)).join(' · ');
  return (
    <Box sx={rowSx} data-testid={`agent-monitoring-row-${id}`}>
      <Box sx={nameSx}>
        <Typography variant="labelMedium" noWrap>
          {agent.name}
        </Typography>
        {agent.status === 'not_evaluated' ? (
          <Typography variant="bodySmall" color="role.textMuted" data-testid={`agent-monitoring-reason-${id}`}>
            {reasonLabel(agent.reason)}
          </Typography>
        ) : agent.fallback === 'live' ? (
          <Typography variant="bodySmall" color="role.textMuted">
            {t('features.agentMonitoring.row.fallback', 'The last run used live traffic.')}
          </Typography>
        ) : null}
      </Box>
      {canManage ? (
        <Select<MonitoringMode>
          size="small"
          value={agent.mode}
          disabled={busy}
          onChange={(event) => onMode(event.target.value)}
          inputProps={{ 'aria-label': t('features.agentMonitoring.row.mode', 'Mode'), 'data-testid': `agent-monitoring-mode-${id}` }}
        >
          {MONITORING_MODES.map((mode) => (
            <MenuItem key={mode} value={mode}>
              {modeLabel(mode)}
            </MenuItem>
          ))}
        </Select>
      ) : (
        <Typography variant="bodyMedium">{modeLabel(agent.mode)}</Typography>
      )}
      <StatusChip variant="chip" tone={STATUS_TONE[agent.status]} label={statusLabel(agent.status)} data-testid={`agent-monitoring-status-${id}`} />
      <Box sx={scoreSx}>
        <Typography variant="bodyMedium" data-testid={`agent-monitoring-score-${id}`}>
          {agent.score === null ? '–' : Math.round(agent.score)}
        </Typography>
        {trend === '' ? null : (
          <Typography variant="bodySmall" color="role.textMuted" data-testid={`agent-monitoring-trend-${id}`}>
            {trend}
          </Typography>
        )}
      </Box>
      <Typography variant="bodySmall" color="role.textMuted" sx={lastSx}>
        {agent.last_run_at === null
          ? ''
          : t('features.agentMonitoring.row.lastRun', '{{when}}, {{count}} turns', {
              when: new Date(agent.last_run_at).toLocaleString(),
              count: agent.judged_turns,
            })}
      </Typography>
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
      {canManage ? (
        <IconButton
          size="small"
          disabled={busy}
          onClick={onRemove}
          aria-label={t('features.agentMonitoring.row.remove', 'Stop watching {{name}}', { name: agent.name })}
          data-testid={`agent-monitoring-remove-${id}`}
        >
          <DeleteOutlineIcon fontSize="small" />
        </IconButton>
      ) : null}
    </Box>
  );
}

const rowSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'grid',
  gridTemplateColumns: 'minmax(8rem, 1fr) 7rem auto 6rem minmax(6rem, 10rem) auto auto',
  alignItems: 'center',
  gap: theme.spacing(1.5),
  padding: theme.spacing(1, 0),
  borderBottom: `1px solid ${theme.vars.palette.divider}`,
});
const nameSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', minWidth: 0 };
const scoreSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column' };
const lastSx: SxProps<Theme> = { textAlign: 'right' };
