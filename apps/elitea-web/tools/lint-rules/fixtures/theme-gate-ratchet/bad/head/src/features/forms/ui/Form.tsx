import { Box, RadioGroup, Select, TextField, Typography } from '@mui/material';
export const Form = () => (
  <Box>
    <Typography component="h3">Owner</Typography>
    <TextField label="Name" />
    <TextField label="Role" select />
    <Select />
    <RadioGroup />
    <select />
  </Box>
);
