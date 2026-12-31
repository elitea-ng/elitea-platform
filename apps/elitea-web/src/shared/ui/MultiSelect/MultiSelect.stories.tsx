import { useState } from 'react';

import Stack from '@mui/material/Stack';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { MultiSelect, type MultiSelectProps } from '.';

const options = [
  { value: 'read', label: 'Read' },
  { value: 'write', label: 'Write', description: 'Changes files in the project' },
  { value: 'delete', label: 'Delete', disabled: true },
];

function Held({ value, onChange, ...rest }: MultiSelectProps) {
  const [held, setHeld] = useState(value);
  return (
    <MultiSelect
      {...rest}
      value={held}
      onChange={(next) => {
        setHeld(next);
        onChange(next);
      }}
    />
  );
}

const meta = {
  title: 'shared/ui/MultiSelect',
  component: MultiSelect,
  parameters: { a11y: { test: 'error' } },
  args: { label: 'Tools', value: ['read', 'write'], options, onChange: fn() },
  render: (args) => <Held {...args} />,
} satisfies Meta<typeof MultiSelect>;

export default meta;
type Story = StoryObj<typeof meta>;

/** A click on a row adds or takes away its value, and the list stays open for the next one. */
export const Default: Story = {
  args: { value: ['read'] },
  play: async ({ canvasElement, args }) => {
    const list = within(canvasElement.ownerDocument.body);
    await userEvent.click(within(canvasElement).getByRole('combobox', { name: 'Tools' }));
    await userEvent.click(list.getByRole('option', { name: /Write/ }));
    await expect(args.onChange).toHaveBeenLastCalledWith(['read', 'write']);
    await expect(list.getByRole('option', { name: 'Read' })).toHaveAttribute('aria-selected', 'true');
  },
};

/** Backspace on a chip removes its value, and the focus stays on the field. */
export const RemoveByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const field = within(canvasElement).getByRole('combobox', { name: 'Tools' });
    await userEvent.tab();
    await expect(field).toHaveFocus();
    await userEvent.tab();
    await expect(within(field).getByRole('button', { name: 'Read' })).toHaveFocus();
    await userEvent.keyboard('{Backspace}');
    await expect(args.onChange).toHaveBeenLastCalledWith(['write']);
    await expect(field).toHaveFocus();
  },
};

/** The border with the label in it, in each state; `text` shows the labels with a comma between them. */
export const Framed: Story = {
  render: ({ value, onChange }) => (
    <Stack spacing={3} sx={{ maxWidth: 320 }}>
      <MultiSelect label="Chips" value={value} options={options} onChange={onChange} field={{ shape: 'framed', size: 'small' }} />
      <MultiSelect label="Text" display="text" value={value} options={options} onChange={onChange} field={{ shape: 'framed', size: 'small' }} />
      <MultiSelect label="Empty" value={[]} options={options} onChange={onChange} field={{ shape: 'framed' }} />
      <MultiSelect label="Placeholder" placeholder="Choose tools" value={[]} options={options} onChange={onChange} field={{ shape: 'framed' }} />
      <MultiSelect label="Wrong" value={value} options={options} onChange={onChange} error="Choose one tool" field={{ shape: 'framed' }} />
      <MultiSelect label="Disabled" value={value} options={options} onChange={onChange} disabled field={{ shape: 'framed' }} />
    </Stack>
  ),
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    // The label of every field stands in its border.
    await expect(canvasElement.querySelectorAll('fieldset > legend')).toHaveLength(6);
    await expect(canvas.getByRole('combobox', { name: 'Text' })).toHaveTextContent('Read, Write');
    await expect(canvas.getByRole('combobox', { name: 'Placeholder' })).toHaveTextContent('Choose tools');
    await expect(canvas.getByRole('combobox', { name: 'Wrong' })).toHaveAccessibleDescription('Choose one tool');
  },
};
