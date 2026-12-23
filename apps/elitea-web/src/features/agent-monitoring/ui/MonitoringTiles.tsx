/** The counts over the list: how many agents are watched, and how many stand where. */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Paper from '@mui/material/Paper';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { MonitoringAgent } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { countByStatus } from '../lib/figures';
import { statusLabel, type MonitoringStatus } from '../lib/monitoring';

const ORDER: readonly MonitoringStatus[] = ['passed', 'warning', 'failed', 'not_evaluated'];

function Tile({ id, label, value }: { readonly id: string; readonly label: string; readonly value: number }): ReactNode {
  return (
    <Paper variant="outlined" sx={tileSx} data-testid={`agent-monitoring-tile-${id}`}>
      <Typography variant="bodySmall" color="role.textMuted">
        {label}
      </Typography>
      <Typography variant="headingSmall" component="p">
        {value}
      </Typography>
    </Paper>
  );
}

export function MonitoringTiles({ agents }: { readonly agents: readonly MonitoringAgent[] }): ReactNode {
  const counts = countByStatus(agents);
  return (
    <Box sx={tilesSx} data-testid="agent-monitoring-tiles">
      <Tile id="monitored" label={t('features.agentMonitoring.tile.monitored', 'Monitored')} value={agents.length} />
      {ORDER.map((status) => (
        <Tile key={status} id={status} label={statusLabel(status)} value={counts[status]} />
      ))}
    </Box>
  );
}

const tilesSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', gap: 1.5 };
const tileSx: SxProps<Theme> = { flex: '1 1 0', minWidth: 'fit-content', px: 2, py: 1.5 };
