import { Avatar, Box, Chip, Dialog, Drawer, Table, Typography } from '@mui/material';
import MuiAvatar from '@mui/material/Avatar';
import AvatarGroup from '@mui/material/AvatarGroup';

export const Panel = () => (
  <Dialog open>
    <Typography component="h1">t</Typography>
    <Box sx={{ p: '1rem', gap: 0.75 }} />
    <Typography color="text.secondary">x</Typography>
    <Table />
    <Chip color="success" label="Active" />
    <Drawer open />
    <Avatar />
    <AvatarGroup>
      <MuiAvatar />
    </AvatarGroup>
  </Dialog>
);
