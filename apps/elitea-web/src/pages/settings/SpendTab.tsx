/**
 * Settings › Analytics › Spend: this project's current-period spend against its
 * budget. `scope=user` shows the caller's own member budget instead (#6732).
 * This was the page `/settings/usage`.
 */
import Box from '@mui/material/Box';
import Paper from '@mui/material/Paper';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { DrawerPageHeader } from '@/shared/ui/settings/DrawerPageHeader';
import { useSelectedProjectStore } from '@/widgets/app-shell';

import type { UsageScope } from './api/projectUsageApi';
import Usage from './Usage';
import { UsageRefreshButton } from './UsageRefreshButton';

export interface SpendTabProps {
  readonly scope: UsageScope;
}

export function SpendTab({ scope }: SpendTabProps) {
  const projectId = useSelectedProjectStore((s) => s.project?.id ?? '');
  return (
    <Paper elevation={0} sx={styles.root}>
      <DrawerPageHeader
        title={t('routes.settings.usage.title', 'Usage')}
        showBorder
        extraContent={<UsageRefreshButton projectId={projectId} scope={scope} />}
      />
      <Box sx={styles.content}>
        <Usage projectId={projectId} scope={scope} />
      </Box>
    </Paper>
  );
}

const styles: Record<string, SxProps<Theme>> = {
  root: {
    display: 'flex',
    flexDirection: 'column',
    height: '100%',
    overflow: 'hidden',
    borderRadius: 'var(--el-shape-radiusSm, 0px)',
  },
  content: { flex: 1, minHeight: 0, overflowY: 'auto' },
};
