/**
 * The workspace's tabs — Graph, Entities, Sources, Statistics — and the
 * button that opens Ask. While the opening tab is still being decided (the
 * graph's size is not known yet), no tab is marked.
 */
import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseTab } from '@/shared/ui/BaseTab';
import { BaseTabs } from '@/shared/ui/BaseTabs';

import type { WorkspaceTab } from '../lib/inventoryView';

const tabBarSx: SxProps<Theme> = {
  flexShrink: 0,
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  gap: 1,
  borderBottom: 1,
  borderColor: 'divider',
  px: 3,
};

export interface WorkspaceTabBarProps {
  readonly tab: WorkspaceTab | null;
  readonly onTab: (tab: WorkspaceTab) => void;
  readonly onOpenAsk: () => void;
}

export function WorkspaceTabBar({ tab, onTab, onOpenAsk }: WorkspaceTabBarProps): React.JSX.Element {
  return (
    <Box sx={tabBarSx}>
      <BaseTabs
        value={tab ?? false}
        onChange={(_event, value: WorkspaceTab) => {
          onTab(value);
        }}
      >
        <BaseTab value="graph" label={t('inventory.tab.graph', 'Graph')} data-testid="inventory-tab-graph" />
        <BaseTab value="entities" label={t('inventory.tab.entities', 'Entities')} data-testid="inventory-tab-entities" />
        <BaseTab value="sources" label={t('inventory.tab.sources', 'Sources')} data-testid="inventory-tab-sources" />
        <BaseTab value="stats" label={t('inventory.tab.stats', 'Statistics')} data-testid="inventory-tab-stats" />
      </BaseTabs>
      <BaseBtn variant="secondary" size="small" data-testid="inventory-open-ask" onClick={onOpenAsk}>
        {t('inventory.ask.open', 'Ask this inventory')}
      </BaseBtn>
    </Box>
  );
}
