/**
 * The graph's inspector (#3972): Details of the selected node, the Filters a
 * walk uses, and the Nodes in view — the canvas's keyboard twin and its text
 * alternative. On a wide screen it is a column beside the canvas; with the
 * Ask panel also open on a narrower one, it folds to an icon rail.
 */
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Tooltip from '@mui/material/Tooltip';
import type { SxProps, Theme } from '@mui/material/styles';
import InfoOutlinedIcon from '@mui/icons-material/InfoOutlined';
import ListIcon from '@mui/icons-material/List';
import TuneIcon from '@mui/icons-material/Tune';

import { t } from '@/shared/i18n';
import { BaseTab } from '@/shared/ui/BaseTab';
import { BaseTabs } from '@/shared/ui/BaseTabs';

/** The inspector's tabs. */
export type InspectorTab = 'details' | 'filters' | 'nodes';

const INSPECTOR_TABS: readonly InspectorTab[] = ['details', 'filters', 'nodes'];

const panelSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', minHeight: 0, height: '100%' };
const bodySx: SxProps<Theme> = { flex: 1, minHeight: 0, overflowY: 'auto', p: 2 };
const railSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 0.5, p: 0.5 };

export interface GraphInspectorProps {
  readonly tab: InspectorTab;
  readonly onTab: (tab: InspectorTab) => void;
  readonly details: React.ReactNode;
  readonly filters: React.ReactNode;
  readonly nodes: React.ReactNode;
}

function tabLabel(tab: InspectorTab): string {
  if (tab === 'filters') return t('inventory.inspector.filters', 'Filters');
  if (tab === 'nodes') return t('inventory.inspector.nodes', 'Nodes');
  return t('inventory.inspector.details', 'Details');
}

export function GraphInspector({ tab, onTab, details, filters, nodes }: GraphInspectorProps): React.JSX.Element {
  return (
    <Box sx={panelSx} data-testid="inventory-graph-inspector">
      <BaseTabs
        value={tab}
        onChange={(_event, value: InspectorTab) => {
          onTab(value);
        }}
      >
        {INSPECTOR_TABS.map((name) => (
          <BaseTab key={name} value={name} label={tabLabel(name)} data-testid={`inventory-inspector-tab-${name}`} />
        ))}
      </BaseTabs>
      <Box sx={bodySx} role="tabpanel" aria-label={tabLabel(tab)}>
        {tab === 'details' ? details : null}
        {tab === 'filters' ? filters : null}
        {tab === 'nodes' ? nodes : null}
      </Box>
    </Box>
  );
}

const RAIL_ICONS: Readonly<Record<InspectorTab, React.ReactNode>> = {
  details: <InfoOutlinedIcon fontSize="small" />,
  filters: <TuneIcon fontSize="small" />,
  nodes: <ListIcon fontSize="small" />,
};

/** The folded inspector: one button per tab, each unfolding it on that tab. */
export function InspectorRail({ onOpen }: { readonly onOpen: (tab: InspectorTab) => void }): React.JSX.Element {
  return (
    <Box sx={railSx} data-testid="inventory-graph-inspector-rail">
      {INSPECTOR_TABS.map((name) => (
        <Tooltip key={name} title={tabLabel(name)} placement="left">
          <IconButton
            size="small"
            aria-label={tabLabel(name)}
            data-testid={`inventory-inspector-rail-${name}`}
            onClick={() => {
              onOpen(name);
            }}
          >
            {RAIL_ICONS[name]}
          </IconButton>
        </Tooltip>
      ))}
    </Box>
  );
}
