import { Box } from '@mui/material';
import type { Avatar, AvatarGroup } from '@mui/material';
import type MuiAvatar from '@mui/material/Avatar';
import type { AvatarProps } from '@mui/material/Avatar';
import type { AvatarGroupProps } from '@mui/material/AvatarGroup';
import type { TableProps } from '@mui/material/Table';
import type { DrawerProps } from '@mui/material/Drawer';

import type { Card, CardActionArea, CardActions, CardContent, CardHeader, CardMedia } from '@mui/material';
import type CardDefault from '@mui/material/Card';
import type { Card as CardNamed } from '@mui/material/Card';
import type CardActionAreaDefault from '@mui/material/CardActionArea';
import type { CardActionArea as CardActionAreaNamed } from '@mui/material/CardActionArea';
import type CardActionsDefault from '@mui/material/CardActions';
import type { CardActions as CardActionsNamed } from '@mui/material/CardActions';
import type CardContentDefault from '@mui/material/CardContent';
import type { CardContent as CardContentNamed } from '@mui/material/CardContent';
import type CardHeaderDefault from '@mui/material/CardHeader';
import type { CardHeader as CardHeaderNamed } from '@mui/material/CardHeader';
import type CardMediaDefault from '@mui/material/CardMedia';
import type { CardMedia as CardMediaNamed } from '@mui/material/CardMedia';

import type { ListItem, ListItemAvatar, ListItemButton, ListItemSecondaryAction } from '@mui/material';
import type ListItemDefault from '@mui/material/ListItem';
import type ListItemAvatarDefault from '@mui/material/ListItemAvatar';
import type ListItemButtonDefault from '@mui/material/ListItemButton';
import type ListItemSecondaryActionDefault from '@mui/material/ListItemSecondaryAction';

export const Footer = (_props: TableProps & Pick<DrawerProps, 'anchor'> & Pick<AvatarProps, 'alt'> & Pick<AvatarGroupProps, 'max'> & { readonly faces?: [typeof Avatar, typeof AvatarGroup, typeof MuiAvatar] }) => <Box sx={{ gap: '0.5rem', color: 'role.textMuted', bgcolor: 'background.tab.hover' }} />;

export type CardParts = [typeof Card, typeof CardActionArea, typeof CardActions, typeof CardContent, typeof CardHeader, typeof CardMedia, typeof CardDefault, typeof CardNamed, typeof CardActionAreaDefault, typeof CardActionAreaNamed, typeof CardActionsDefault, typeof CardActionsNamed, typeof CardContentDefault, typeof CardContentNamed, typeof CardHeaderDefault, typeof CardHeaderNamed, typeof CardMediaDefault, typeof CardMediaNamed];

export type ListRowParts = [typeof ListItem, typeof ListItemAvatar, typeof ListItemButton, typeof ListItemSecondaryAction, typeof ListItemDefault, typeof ListItemAvatarDefault, typeof ListItemButtonDefault, typeof ListItemSecondaryActionDefault];
