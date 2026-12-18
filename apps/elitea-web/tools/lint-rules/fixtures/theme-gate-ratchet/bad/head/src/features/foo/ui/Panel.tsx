import { Avatar, Box, Card, Chip, Dialog, Drawer, ListItem, ListItemAvatar, Table, TextField, Typography } from '@mui/material';
import MuiAvatar from '@mui/material/Avatar';
import AvatarGroup from '@mui/material/AvatarGroup';
import CardActionArea from '@mui/material/CardActionArea';
import ListItemButton from '@mui/material/ListItemButton';
import ListItemSecondaryAction from '@mui/material/ListItemSecondaryAction';

import art from '@/assets/empty-states/applications-light.webp';

export const Panel = () => (
  <Dialog open>
    <img src={art} alt="" />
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
    <Card />
    <CardActionArea />
    <TextField type="search" />
    <ListItem>
      <ListItemAvatar />
      <ListItemButton />
      <ListItemSecondaryAction />
    </ListItem>
  </Dialog>
);
