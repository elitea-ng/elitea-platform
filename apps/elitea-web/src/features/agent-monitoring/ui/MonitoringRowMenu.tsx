/**
 * The menu of a watched agent: Open agent and Open run for everyone who reads
 * the list, Stop watching for a person who may change it.
 */
import { useId, useState, type ReactNode } from 'react';

import MoreVertIcon from '@mui/icons-material/MoreVert';
import IconButton from '@mui/material/IconButton';
import Menu from '@mui/material/Menu';
import MenuItem from '@mui/material/MenuItem';
import Typography from '@mui/material/Typography';

import type { MonitoringAgent } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

export interface MonitoringRowMenuProps {
  readonly agent: MonitoringAgent;
  readonly onOpenAgent: (() => void) | undefined;
  readonly onOpenRun: () => void;
  /** Absent when the person may not change the list: the item is then not there. */
  readonly onRemove: (() => void) | undefined;
}

export function MonitoringRowMenu({ agent, onOpenAgent, onOpenRun, onRemove }: MonitoringRowMenuProps): ReactNode {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const menuId = useId();
  const id = agent.application_id;
  const choose = (action: () => void) => () => {
    setAnchor(null);
    action();
  };
  return (
    <>
      <IconButton
        size="small"
        aria-label={t('features.agentMonitoring.row.menu', 'Actions for {{name}}', { name: agent.name })}
        aria-haspopup="menu"
        aria-expanded={anchor !== null}
        aria-controls={anchor === null ? undefined : menuId}
        data-testid={`agent-monitoring-menu-${id}`}
        onClick={(event) => setAnchor(event.currentTarget)}
      >
        <MoreVertIcon fontSize="small" />
      </IconButton>
      <Menu id={menuId} anchorEl={anchor} open={anchor !== null} onClose={() => setAnchor(null)}>
        {onOpenAgent !== undefined && (
          <MenuItem data-testid={`agent-monitoring-open-agent-${id}`} onClick={choose(onOpenAgent)}>
            <Typography variant="labelMedium">{t('features.agentMonitoring.row.openAgent', 'Open agent')}</Typography>
          </MenuItem>
        )}
        <MenuItem data-testid={`agent-monitoring-open-run-${id}`} disabled={agent.last_run_id === null} onClick={choose(onOpenRun)}>
          <Typography variant="labelMedium">{t('features.agentMonitoring.row.openRun', 'Open run')}</Typography>
        </MenuItem>
        {onRemove !== undefined && (
          <MenuItem data-testid={`agent-monitoring-remove-${id}`} onClick={choose(onRemove)}>
            <Typography variant="labelMedium">{t('features.agentMonitoring.row.stopWatching', 'Stop watching')}</Typography>
          </MenuItem>
        )}
      </Menu>
    </>
  );
}
