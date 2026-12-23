import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';

import { COLOR_SCHEME_ATTRIBUTE } from '@/shared/brand';

import { BaseBtn } from '.';

/** The page surface of both schemes, so that the contrast check reads each label in each scheme. */
function BothSchemes({ children }: { readonly children: React.ReactNode }) {
  return (['dark', 'light'] as const).map((scheme) => (
    <Box
      key={scheme}
      {...{ [COLOR_SCHEME_ATTRIBUTE]: scheme }}
      sx={(theme: Theme) => ({ display: 'flex', gap: 2, padding: 2, backgroundColor: theme.vars.palette.background.default })}
    >
      {children}
    </Box>
  ));
}

const meta = {
  title: 'shared/ui/BaseBtn',
  component: BaseBtn,
  parameters: { a11y: { test: 'error' } },
  args: { children: 'Save', onClick: fn() },
} satisfies Meta<typeof BaseBtn>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Contained: Story = {
  args: { variant: 'contained' },
};

export const Secondary: Story = {
  args: { variant: 'secondary' },
};

export const Special: Story = {
  args: { variant: 'special' },
};

/** MUI's `outlined`: the label is the text colour, red for a destructive action, in both schemes. */
export const Outlined: Story = {
  args: { variant: 'outlined' },
  render: (args) => (
    <BothSchemes>
      <BaseBtn {...args}>Go back</BaseBtn>
      <BaseBtn {...args} color="error">
        Stop agent
      </BaseBtn>
    </BothSchemes>
  ),
  play: async ({ canvasElement }) => {
    const [button] = within(canvasElement).getAllByRole('button', { name: 'Go back' });
    if (button === undefined) throw new Error('no Go back button');
    await userEvent.tab();
    await expect(button).toHaveFocus();
  },
};

/** `color="inherit"` takes the colour of the alert. The first one has the focus: the accessibility check reads its label on the focus fill. */
export const InheritOnAlert: Story = {
  args: { color: 'inherit', size: 'small' },
  render: (args) => (
    <BothSchemes>
      <Alert severity="error" variant="filled" action={<BaseBtn {...args}>Copy</BaseBtn>}>
        The request failed
      </Alert>
      <Alert severity="error" action={<BaseBtn {...args}>Retry</BaseBtn>}>
        The list did not load
      </Alert>
    </BothSchemes>
  ),
  play: async ({ canvasElement }) => {
    const [button] = within(canvasElement).getAllByRole('button', { name: 'Copy' });
    if (button === undefined) throw new Error('no Copy button');
    await userEvent.tab();
    await expect(button).toHaveFocus();
    const alert = button.closest('[role="alert"]');
    if (alert === null) throw new Error('the button is outside its alert');
    await expect(getComputedStyle(button).color).toBe(getComputedStyle(alert).color);
  },
};

export const Disabled: Story = {
  args: { variant: 'contained', disabled: true },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('button')).toBeDisabled();
  },
};

export const Loading: Story = {
  args: { variant: 'contained', loading: true },
};

/** Keyboard path: Tab focuses, Enter/Space activate — native `<button>`. */
export const ActivatesWithKeyboard: Story = {
  args: { variant: 'contained' },
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    const button = canvas.getByRole('button');
    await userEvent.tab();
    await expect(button).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onClick).toHaveBeenCalledTimes(1);
    await userEvent.keyboard(' ');
    await expect(args.onClick).toHaveBeenCalledTimes(2);
  },
};
