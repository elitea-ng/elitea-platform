/**
 * The menu of a run row (issue 4144): Analytics, for a person who may see the
 * usage of the project, and Export to Excel.
 */
import { useId, useState, type ReactNode } from 'react';

import MoreVertIcon from '@mui/icons-material/MoreVert';
import IconButton from '@mui/material/IconButton';
import Menu from '@mui/material/Menu';
import MenuItem from '@mui/material/MenuItem';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

export interface RunRowMenuProps {
  readonly runId: string;
  /** Absent when the caller may not see the usage: the item is then not there. */
  readonly onOpenAnalytics: (() => void) | undefined;
  readonly onExport: () => void;
  readonly isExporting: boolean;
}

export function RunRowMenu({ runId, onOpenAnalytics, onExport, isExporting }: RunRowMenuProps): ReactNode {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const menuId = useId();
  const choose = (action: () => void) => () => {
    setAnchor(null);
    action();
  };
  return (
    <>
      <IconButton
        size="small"
        aria-label={t('features.agentEvaluation.runs.menu', 'Run actions')}
        aria-haspopup="menu"
        aria-expanded={anchor !== null}
        aria-controls={anchor === null ? undefined : menuId}
        data-testid={`evaluation-run-menu-${runId}`}
        onClick={(event) => setAnchor(event.currentTarget)}
      >
        <MoreVertIcon fontSize="small" />
      </IconButton>
      <Menu id={menuId} anchorEl={anchor} open={anchor !== null} onClose={() => setAnchor(null)}>
        {onOpenAnalytics !== undefined && (
          <MenuItem data-testid={`evaluation-run-analytics-${runId}`} onClick={choose(onOpenAnalytics)}>
            <Typography variant="labelMedium">{t('features.agentEvaluation.runs.analytics', 'Analytics')}</Typography>
          </MenuItem>
        )}
        <MenuItem data-testid={`evaluation-run-export-${runId}`} disabled={isExporting} onClick={choose(onExport)}>
          <Typography variant="labelMedium">{t('features.agentEvaluation.runs.export', 'Export to Excel')}</Typography>
        </MenuItem>
      </Menu>
    </>
  );
}
