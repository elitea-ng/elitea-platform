import { Box } from '@mui/material';
import type { Avatar, AvatarGroup } from '@mui/material';
import type MuiAvatar from '@mui/material/Avatar';
import type { AvatarProps } from '@mui/material/Avatar';
import type { AvatarGroupProps } from '@mui/material/AvatarGroup';
import type { TableProps } from '@mui/material/Table';
import type { DrawerProps } from '@mui/material/Drawer';

export const Footer = (_props: TableProps & Pick<DrawerProps, 'anchor'> & Pick<AvatarProps, 'alt'> & Pick<AvatarGroupProps, 'max'> & { readonly faces?: [typeof Avatar, typeof AvatarGroup, typeof MuiAvatar] }) => <Box sx={{ gap: '0.5rem', color: 'role.textMuted', bgcolor: 'background.tab.hover' }} />;
