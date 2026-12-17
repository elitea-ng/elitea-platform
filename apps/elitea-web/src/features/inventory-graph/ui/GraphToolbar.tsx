/**
 * The canvas toolbar (#3972): zoom, fit, re-layout, the layout choice, clear
 * and export. Every control is an icon button with a name and a tooltip, so
 * a screen reader hears what each does and a mouse user can see it.
 */
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Tooltip from '@mui/material/Tooltip';
import type { SxProps, Theme } from '@mui/material/styles';
import AutorenewIcon from '@mui/icons-material/Autorenew';
import DeleteSweepOutlinedIcon from '@mui/icons-material/DeleteSweepOutlined';
import FileDownloadOutlinedIcon from '@mui/icons-material/FileDownloadOutlined';
import FitScreenIcon from '@mui/icons-material/FitScreen';
import ZoomInIcon from '@mui/icons-material/ZoomIn';
import ZoomOutIcon from '@mui/icons-material/ZoomOut';

import { t } from '@/shared/i18n';

import { GRAPH_LAYOUTS, type GraphLayoutName } from '../lib/cyBridge';

const barSx: SxProps<Theme> = (theme) => ({
  display: 'flex',
  flexWrap: 'wrap',
  alignItems: 'center',
  gap: 0.5,
  p: 0.5,
  borderRadius: theme.vars.shape.radiusSm,
  backgroundColor: theme.vars.palette.background.paper,
  border: `1px solid ${theme.vars.palette.divider}`,
});
const layoutSx: SxProps<Theme> = (theme) => ({ minWidth: theme.spacing(16) });

/** What each toolbar button does. */
interface GraphToolbarActions {
  readonly onZoomIn: () => void;
  readonly onZoomOut: () => void;
  readonly onFit: () => void;
  readonly onRelayout: () => void;
  readonly onClear: () => void;
  readonly onExport: () => void;
}

export interface GraphToolbarProps {
  readonly actions: GraphToolbarActions;
  readonly layout: GraphLayoutName;
  readonly onLayout: (layout: GraphLayoutName) => void;
  readonly disabled: boolean;
}

function layoutLabel(layout: GraphLayoutName): string {
  if (layout === 'concentric') return t('inventory.canvas.layoutConcentric', 'Concentric');
  if (layout === 'breadthfirst') return t('inventory.canvas.layoutTree', 'Tree');
  return t('inventory.canvas.layoutForce', 'Force-directed');
}

function ToolButton({
  label,
  testId,
  disabled,
  onClick,
  children,
}: {
  readonly label: string;
  readonly testId: string;
  readonly disabled: boolean;
  readonly onClick: () => void;
  readonly children: React.ReactNode;
}): React.JSX.Element {
  return (
    <Tooltip title={label}>
      {/* The span keeps the tooltip working on a disabled button. */}
      <span>
        <IconButton size="small" aria-label={label} data-testid={testId} disabled={disabled} onClick={onClick}>
          {children}
        </IconButton>
      </span>
    </Tooltip>
  );
}

export function GraphToolbar({ actions, layout, onLayout, disabled }: GraphToolbarProps): React.JSX.Element {
  return (
    <Box sx={barSx} role="toolbar" aria-label={t('inventory.canvas.toolbar', 'Graph tools')} data-testid="inventory-graph-toolbar">
      <ToolButton label={t('inventory.canvas.zoomIn', 'Zoom in')} testId="inventory-graph-zoom-in" disabled={disabled} onClick={actions.onZoomIn}>
        <ZoomInIcon fontSize="small" />
      </ToolButton>
      <ToolButton label={t('inventory.canvas.zoomOut', 'Zoom out')} testId="inventory-graph-zoom-out" disabled={disabled} onClick={actions.onZoomOut}>
        <ZoomOutIcon fontSize="small" />
      </ToolButton>
      <ToolButton label={t('inventory.canvas.fit', 'Fit to screen')} testId="inventory-graph-fit" disabled={disabled} onClick={actions.onFit}>
        <FitScreenIcon fontSize="small" />
      </ToolButton>
      <ToolButton label={t('inventory.canvas.relayout', 'Re-run layout')} testId="inventory-graph-relayout" disabled={disabled} onClick={actions.onRelayout}>
        <AutorenewIcon fontSize="small" />
      </ToolButton>
      <TextField
        select
        size="small"
        sx={layoutSx}
        label={t('inventory.canvas.layout', 'Layout')}
        value={layout}
        slotProps={{ htmlInput: { 'data-testid': 'inventory-graph-layout' } }}
        onChange={(event) => {
          onLayout(event.target.value as GraphLayoutName);
        }}
      >
        {GRAPH_LAYOUTS.map((name) => (
          <MenuItem key={name} value={name}>
            {layoutLabel(name)}
          </MenuItem>
        ))}
      </TextField>
      <ToolButton label={t('inventory.canvas.clear', 'Clear the graph')} testId="inventory-graph-clear" disabled={disabled} onClick={actions.onClear}>
        <DeleteSweepOutlinedIcon fontSize="small" />
      </ToolButton>
      <ToolButton label={t('inventory.canvas.export', 'Export as PNG')} testId="inventory-graph-export" disabled={disabled} onClick={actions.onExport}>
        <FileDownloadOutlinedIcon fontSize="small" />
      </ToolButton>
    </Box>
  );
}
