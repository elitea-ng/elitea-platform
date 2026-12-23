import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { BaseBtn } from '../BaseBtn';
import { LockIcon } from '../icons/lock-icon';
import { StatusPage } from '.';

const onRetry = fn();

const meta = {
  title: 'shared/ui/StatusPage',
  component: StatusPage,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
  args: { testId: 'status-page', title: 'Sign in to continue' },
} satisfies Meta<typeof StatusPage>;

export default meta;
type Story = StoryObj<typeof meta>;

/** The title alone, under the brand mark and the product name. */
export const TitleOnly: Story = {
  play: async ({ canvasElement }) => {
    const page = within(within(canvasElement).getByRole('main'));
    await expect(page.getByRole('heading', { level: 1, name: 'Sign in to continue' })).toBeInTheDocument();
    await expect(page.getByTestId('brand-logo-mark')).toBeInTheDocument();
    await expect(page.queryByRole('button')).not.toBeInTheDocument();
  },
};

/** The code is decoration: a screen reader hears the title. */
export const WithCode: Story = {
  args: {
    code: '404',
    title: 'Page not found',
    actions: (
      <Button variant="contained" href="/">
        Go to the home page
      </Button>
    ),
  },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('404').closest('svg')).toHaveAttribute('aria-hidden', 'true');
    await expect(canvas.getByRole('link', { name: 'Go to the home page' })).toBeInTheDocument();
  },
};

export const WithIcon: Story = {
  args: { icon: <LockIcon />, title: 'You do not have access to this page' },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const icons = canvas.getByRole('main').querySelectorAll('[aria-hidden="true"] > svg');
    await expect(icons).toHaveLength(1);
  },
};

export const WithTextAndActions: Story = {
  args: {
    title: "We couldn't check your permissions",
    children: (
      <Typography component="p" variant="bodyMedium">
        The server did not answer. Your access has not changed.
      </Typography>
    ),
    actions: (
      <>
        <Button variant="contained" onClick={onRetry}>
          Try again
        </Button>
        <BaseBtn variant="secondary">Go back</BaseBtn>
      </>
    ),
  },
  play: async ({ canvasElement }) => {
    onRetry.mockClear();
    const canvas = within(canvasElement);
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'Try again' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(onRetry).toHaveBeenCalledTimes(1);
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'Go back' })).toHaveFocus();
  },
};

/** Under a shell the page takes the height it is given, not the whole viewport. */
export const InsideAShell: Story = {
  args: { minHeight: '20rem' },
  play: async ({ canvasElement }) => {
    await expect(getComputedStyle(within(canvasElement).getByRole('main')).minHeight).toBe('320px');
  },
};
