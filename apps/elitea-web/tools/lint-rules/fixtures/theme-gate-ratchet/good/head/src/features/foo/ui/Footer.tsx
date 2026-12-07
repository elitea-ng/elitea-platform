import { Box } from '@mui/material';
import type { TableProps } from '@mui/material/Table';
import type { DrawerProps } from '@mui/material/Drawer';

export const Footer = (_props: TableProps & Pick<DrawerProps, 'anchor'>) => <Box sx={{ gap: '0.5rem', color: 'role.textMuted', bgcolor: 'background.tab.hover' }} />;
