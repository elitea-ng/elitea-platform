import { type ComponentProps, useState } from 'react';

import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import { OutputContractField } from '.';

/** The editor that owns the agent keeps the contract. */
function Editor({ value: initial, onChange, ...rest }: ComponentProps<typeof OutputContractField>) {
  const [value, setValue] = useState(initial);
  return (
    <OutputContractField
      {...rest}
      value={value}
      onChange={(next) => {
        setValue(next);
        onChange(next);
      }}
    />
  );
}

const meta = {
  title: 'shared/ui/OutputContractField',
  component: OutputContractField,
  parameters: { a11y: { test: 'error' } },
  args: { value: null, onChange: fn() },
  // A new value from the controls starts the owner again.
  render: (args) => <Editor key={JSON.stringify(args.value)} {...args} />,
  decorators: [
    (Story) => (
      <Box sx={{ maxWidth: '30rem' }}>
        <Story />
      </Box>
    ),
  ],
} satisfies Meta<typeof OutputContractField>;

export default meta;
type Story = StoryObj<typeof meta>;

export const NoContract: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('combobox', { name: /Output contract/ })).toHaveTextContent('None');
    await expect(canvas.queryByRole('textbox')).not.toBeInTheDocument();
  },
};

/** The type opens with Enter. A new schema starts from an empty object, so it is valid at once. */
export const ChoosesSchemaByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.tab();
    await expect(canvas.getByRole('combobox', { name: /Output contract/ })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await waitFor(() => expect(body.getByRole('option', { name: 'None' })).toHaveFocus());
    await userEvent.keyboard('{ArrowDown}');
    await expect(body.getByRole('option', { name: 'JSON Schema' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onChange).toHaveBeenCalledWith({ type: 'json_schema', schema: { type: 'object' } });
    await expect(await canvas.findByRole('textbox', { name: 'JSON Schema' })).toHaveValue('{\n  "type": "object"\n}');
  },
};

export const JsonSchema: Story = {
  args: {
    value: {
      type: 'json_schema',
      schema: { type: 'object', properties: { risk: { type: 'string' } }, required: ['risk'] },
    },
  },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('textbox', { name: 'JSON Schema' })).toHaveDisplayValue(/"required"/);
    await expect(canvas.getByText('The final answer must be JSON that agrees with this schema.')).toBeVisible();
  },
};

/** Text that is not JSON shows the error, and the page keeps the last valid schema. */
export const InvalidJson: Story = {
  args: { value: { type: 'json_schema', schema: { type: 'object' } } },
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    const field = canvas.getByRole('textbox', { name: 'JSON Schema' });
    await userEvent.type(field, ',');
    await expect(await canvas.findByText(/^This text is not valid JSON/)).toBeVisible();
    await expect(field).toBeInvalid();
    await expect(args.onChange).not.toHaveBeenCalled();
  },
};

/** Valid JSON that is not an object has its own message. */
export const NotAnObject: Story = {
  args: { value: { type: 'json_schema', schema: {} } },
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    const field = canvas.getByRole('textbox', { name: 'JSON Schema' });
    await userEvent.clear(field);
    await userEvent.type(field, '1');
    await expect(await canvas.findByText(/^The schema must be a JSON object/)).toBeVisible();
    await expect(args.onChange).not.toHaveBeenCalled();
  },
};

export const Regex: Story = {
  args: { value: { type: 'regex', pattern: '^(yes|no)$' } },
  play: async ({ canvasElement, args }) => {
    const field = within(canvasElement).getByRole('textbox', { name: 'Regular expression (RE2)' });
    await expect(field).toHaveValue('^(yes|no)$');
    await userEvent.type(field, '!');
    await expect(args.onChange).toHaveBeenCalledWith({ type: 'regex', pattern: '^(yes|no)$!' });
  },
};

export const Format: Story = {
  args: { value: { type: 'format', format: 'markdown' } },
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    const format = canvas.getAllByRole('combobox')[1];
    if (!format) throw new Error('the format has no field');
    await expect(format).toHaveTextContent('Markdown');
    await userEvent.click(format);
    await userEvent.click(await within(canvasElement.ownerDocument.body).findByRole('option', { name: 'CSV' }));
    await expect(args.onChange).toHaveBeenCalledWith({ type: 'format', format: 'csv' });
    await waitFor(() => expect(format).toHaveTextContent('CSV'));
  },
};

export const Disabled: Story = {
  args: { value: { type: 'regex', pattern: '^(yes|no)$' }, disabled: true },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('combobox')).toHaveAttribute('aria-disabled', 'true');
    await expect(canvas.getByRole('textbox')).toBeDisabled();
  },
};
