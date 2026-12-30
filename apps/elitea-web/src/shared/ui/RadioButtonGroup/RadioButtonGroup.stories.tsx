import FormLabel from '@mui/material/FormLabel';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { RadioButtonGroup } from '.';

const ITEMS = [
  { value: 'a', label: 'Option A', description: 'The first option.' },
  { value: 'b', label: 'Option B', info: 'Why you might pick B.' },
  { value: 'c', label: 'Option C', disabled: true },
];

const meta = {
  title: 'shared/ui/RadioButtonGroup',
  component: RadioButtonGroup,
  parameters: { a11y: { test: 'error' } },
  args: {
    items: ITEMS,
    onChange: fn(),
    'aria-label': 'Choose an option',
  },
} satisfies Meta<typeof RadioButtonGroup>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Default: Story = {};

export const WithSelection: Story = {
  args: { value: 'b' },
};

export const WrapsRows: Story = {
  args: { wrapRow: true },
};

export const AllDisabled: Story = {
  args: { disabled: true },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('radio', { name: /^Option A/ })).toBeDisabled();
  },
};

export const SelectsOnClick: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await userEvent.click(canvas.getByRole('radio', { name: /^Option A/ }));
    await expect(args.onChange).toHaveBeenCalledWith('a');
  },
};

/** Keyboard path: Tab focuses the group, arrow keys move the roving selection. */
export const NavigatesWithArrowKeys: Story = {
  args: { value: 'a' },
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    const first = canvas.getByRole('radio', { name: /^Option A/ });
    first.focus();
    await expect(first).toHaveFocus();
    await userEvent.keyboard('{ArrowDown}');
    await expect(args.onChange).toHaveBeenCalledWith('b');
  },
};

/** One option under another, small, named by the heading over it, with a note under an option. */
export const Column: Story = {
  render: () => (
    <>
      <FormLabel id="hire-mode">How to hire</FormLabel>
      <RadioButtonGroup
        direction="column"
        size="small"
        aria-labelledby="hire-mode"
        defaultValue="install"
        onChange={fn()}
        items={[
          { value: 'install', label: 'Install', after: <Typography variant="bodySmall">Pinned to this version</Typography> },
          { value: 'fork', label: 'Fork', description: 'An editable copy', info: 'It remembers its version' },
          { value: 'link', label: 'Link', disabled: true },
        ]}
      />
    </>
  ),
  play: async ({ canvasElement }) => {
    const group = within(within(canvasElement).getByRole('radiogroup', { name: 'How to hire' }));
    const install = group.getByRole('radio', { name: 'Install' });
    const fork = group.getByRole('radio', { name: 'Fork An editable copy' });
    await expect(fork.getBoundingClientRect().top).toBeGreaterThan(install.getBoundingClientRect().bottom);
    // The button is level with the first line of its label, also with a description under it.
    const middle = (element: HTMLElement) => element.getBoundingClientRect().top + element.getBoundingClientRect().height / 2;
    await expect(Math.abs(middle(fork) - middle(group.getByText('Fork')))).toBeLessThan(2);
    await userEvent.click(fork);
    await expect(fork).toBeChecked();
  },
};
