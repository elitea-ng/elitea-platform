import { Box, Typography } from '@mui/material';
import TextField, { type TextFieldProps } from '@mui/material/TextField';
import { FormSection } from '@/shared/ui/form-section';
import { InputBase } from '@/shared/ui/InputBase';
import { RadioButtonGroup } from '@/shared/ui/RadioButtonGroup';
import { SingleSelect } from '@/shared/ui/SingleSelect';
export const Form = (props: TextFieldProps) => (
  <FormSection title="Owner">
    <TextField label="Name" {...props} />
    <InputBase label="Role" />
    <SingleSelect label="Team" />
    <RadioButtonGroup label="Access" />
    <input type="file" />
    <Box>
      <Typography component="h3">One field is not a section</Typography>
      <InputBase label="Note" />
    </Box>
  </FormSection>
);
