import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { ToolListError } from '.';

const meta = {
  title: 'shared/ui/ToolListError',
  component: ToolListError,
  parameters: { a11y: { test: 'error' } },
  args: { onRetry: fn() },
} satisfies Meta<typeof ToolListError>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('alert')).toHaveTextContent('The tool list did not load. Try again.');
    await userEvent.click(canvas.getByRole('button', { name: 'Retry' }));
    await expect(args.onRetry).toHaveBeenCalledTimes(1);
  },
};

export const RetriesByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    await userEvent.tab();
    await expect(within(canvasElement).getByRole('button', { name: 'Retry' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onRetry).toHaveBeenCalledTimes(1);
  },
};

/** The failed read is not a tool list, so the caller names it. */
export const OwnMessage: Story = {
  args: { message: 'The tool settings did not load. Try again.' },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByRole('alert')).toHaveTextContent(
      'The tool settings did not load. Try again.',
    );
  },
};

/** The server gave a reason that a second read can fix: its sentence, and Retry. */
export const RetryableFailure: Story = {
  args: { failure: { message: 'The MCP server did not answer in time.', retryable: true } },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('alert')).toHaveTextContent('The MCP server did not answer in time.');
    await expect(canvas.getByRole('button', { name: 'Retry' })).toBeInTheDocument();
  },
};

/** The server gave a reason that a second read cannot fix: no Retry. */
export const FinalFailure: Story = {
  args: { failure: { message: 'The MCP server refused the credential of this toolkit.', retryable: false } },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('alert')).toHaveTextContent('The MCP server refused the credential of this toolkit.');
    await expect(canvas.queryByRole('button')).not.toBeInTheDocument();
  },
};

/** A setting of the deployment, not a failure: a status, and no Retry. */
export const DiscoveryDisabled: Story = {
  args: { discoveryDisabled: true },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('status')).toHaveTextContent('Tool discovery is turned off on this deployment.');
    await expect(canvas.queryByRole('alert')).not.toBeInTheDocument();
    await expect(canvas.queryByRole('button')).not.toBeInTheDocument();
  },
};
