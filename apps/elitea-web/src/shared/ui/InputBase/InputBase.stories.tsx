import { useState } from 'react';

import Autocomplete from '@mui/material/Autocomplete';
import Stack from '@mui/material/Stack';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { InputBase } from '.';

const meta = {
  title: 'shared/ui/input/InputBase',
  component: InputBase,
  parameters: { a11y: { test: 'error' } },
  args: { label: 'Field label', onChange: fn() },
} satisfies Meta<typeof InputBase>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Default: Story = {
  args: { value: '' },
};

export const WithTooltipDescription: Story = {
  args: { value: '', tooltipDescription: 'Extra context shown next to the label' },
};

export const Multiline: Story = {
  args: {
    value: 'Line one\nLine two',
    expand: { minRows: 3, maxRows: 8 },
  },
};

export const WithActionsToolbarForced: Story = {
  args: {
    value: 'Copy me',
    actions: { enabled: true, forceShow: true },
  },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('button', { name: 'Copy to clipboard' })).toBeInTheDocument();
  },
};

export const ExpandToggle: Story = {
  args: {
    value: 'Row one\nRow two\nRow three\nRow four\nRow five',
    expand: { minRows: 2, maxRows: 6, collapsed: true },
    actions: { enabled: true, forceShow: true },
  },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const expandBtn = canvas.getByRole('button', { name: 'Expand field' });
    await userEvent.click(expandBtn);
    await expect(canvas.getByRole('button', { name: 'Collapse field' })).toBeInTheDocument();
  },
};

/** A controlled, interactive render — verifies the field actually accepts typed input. */
export const Controlled: Story = {
  render: (args) => {
    function ControlledInputBase() {
      const [value, setValue] = useState('');
      return (
        <InputBase
          {...args}
          value={value}
          onChange={(event) => {
            setValue(event.target.value);
          }}
        />
      );
    }
    return <ControlledInputBase />;
  },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const input = canvas.getByLabelText('Field label');
    await userEvent.type(input, 'typed text');
    await expect(input).toHaveValue('typed text');
  },
};

/** The border with the label in it, as screens draw it with a MUI `TextField`: each state, and several lines. */
export const Framed: Story = {
  render: () => (
    <Stack spacing={3} sx={{ maxWidth: 320 }}>
      <InputBase shape="framed" label="Empty" size="small" />
      <InputBase shape="framed" label="Agent name" defaultValue="Analyst" size="small" helperText="Project members see it" />
      <InputBase shape="framed" label="Wrong name" defaultValue="Analyst" size="small" error helperText="This name is taken" />
      <InputBase shape="framed" label="Required" defaultValue="Analyst" required />
      <InputBase shape="framed" label="Disabled" defaultValue="Analyst" disabled />
      <InputBase shape="framed" label="Description" defaultValue="Prepares reports." expand={{ minRows: 3 }} fullWidth />
    </Stack>
  ),
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    // The label of every field stands in its border.
    await expect(canvasElement.querySelectorAll('fieldset > legend')).toHaveLength(6);
    await expect(canvas.getByRole('textbox', { name: 'Description' }).tagName).toBe('TEXTAREA');
    await expect(canvas.getByRole('textbox', { name: 'Agent name' })).toHaveAccessibleDescription('Project members see it');
    await expect(canvas.getByRole('textbox', { name: 'Wrong name' })).toBeInvalid();
    await expect(canvas.getByRole('textbox', { name: 'Disabled' })).toBeDisabled();
  },
};

/** No border and no label of its own: the place around it draws the frame, and `label` is only read out. */
export const Bare: Story = {
  render: () => <InputBase shape="bare" label="Conversation name" placeholder="Name this conversation" />,
  play: async ({ canvasElement }) => {
    const input = within(canvasElement).getByRole('textbox', { name: 'Conversation name' });
    await userEvent.type(input, 'Reports');
    await expect(input).toHaveValue('Reports');
  },
};

const AGENTS = ['Analyst', 'Editor', 'Researcher'];

/** The framed field as the input of a MUI `Autocomplete`: it takes all that `renderInput` hands over. */
export const InAutocomplete: Story = {
  render: () => (
    <Autocomplete
      options={AGENTS}
      sx={{ maxWidth: 320 }}
      renderInput={(params) => <InputBase shape="framed" {...params} label="Agent" />}
    />
  ),
  play: async ({ canvasElement }) => {
    const input = within(canvasElement).getByRole('combobox', { name: 'Agent' });
    await userEvent.type(input, 'edi');
    await userEvent.click(within(canvasElement.ownerDocument.body).getByRole('option', { name: 'Editor' }));
    await expect(input).toHaveValue('Editor');
  },
};
