import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { WELCOME_MESSAGE_ID } from '@/shared/lib/enums';

import { FailureReference } from '.';

const meta = {
  title: 'shared/ui/FailureReference',
  component: FailureReference,
  parameters: { a11y: { test: 'error' } },
  args: {
    messageId: 'msg-1024',
    code: 'model_timeout',
    supportRef: 'sr-story0042',
    executionId: 'exec-77',
  },
} satisfies Meta<typeof FailureReference>;

export default meta;
type Story = StoryObj<typeof meta>;

const SUMMARY = 'Details for support';

/** Closed, as a failed answer first shows it. */
export const Closed: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText(SUMMARY)).toBeVisible();
    await expect(canvas.getByTestId('failure-reference')).not.toHaveAttribute('open');
  },
};

export const Open: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.click(canvas.getByText(SUMMARY));
    const details = canvas.getByTestId('failure-reference');
    await expect(details).toHaveAttribute('open');
    await expect(details.querySelector('pre')?.textContent).toBe(
      'Error code: model_timeout\nSupport ref: sr-story0042\nExecution ID: exec-77\nMessage ID: msg-1024',
    );
  },
};

/** The failed request's own reference and trace id win over the `supportRef` prop. */
export const FromFailedRequest: Story = {
  args: {
    error: { kind: 'http', supportRef: 'sr-request0007', traceId: '4bf92f3577b34da6a3ce929d0e0e4736' },
  },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.click(canvas.getByText(SUMMARY));
    const details = canvas.getByTestId('failure-reference');
    await expect(details).toHaveTextContent('Support ref: sr-request0007');
    await expect(details).toHaveTextContent('Trace ID: 4bf92f3577b34da6a3ce929d0e0e4736');
    await expect(details).not.toHaveTextContent('sr-story0042');
  },
};

/** Tab from the open summary, then Enter, copies the whole reference. The clipboard is a stub: a CI runner may have none. */
export const CopiesByKeyboard: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.click(canvas.getByText(SUMMARY));
    const writeText = fn(() => Promise.resolve());
    // An own property over the browser's getter: it works where the page has no clipboard, and its removal restores it.
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    try {
      await userEvent.tab();
      await expect(canvas.getByRole('button', { name: 'Copy error reference' })).toHaveFocus();
      await userEvent.keyboard('{Enter}');
      await expect(writeText).toHaveBeenCalledWith(
        'Error code: model_timeout\nSupport ref: sr-story0042\nExecution ID: exec-77\nMessage ID: msg-1024',
      );
    } finally {
      Reflect.deleteProperty(navigator, 'clipboard');
    }
  },
};

/** No server answered, so there is no support reference, and the caller says why. */
export const WithoutSupportReference: Story = {
  args: {
    messageId: 'msg-1024',
    code: 'local_run_failed',
    supportRef: undefined,
    executionId: undefined,
    noSupportRefNote: 'This turn ran on your computer, so the server has no record of it.',
  },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.click(canvas.getByText(SUMMARY));
    await expect(canvas.getByTestId('failure-reference-no-support-ref')).toBeVisible();
  },
};

/** A message of the client itself: nothing a log lookup can use, and nothing to copy. */
export const NoReference: Story = {
  args: { messageId: WELCOME_MESSAGE_ID, code: undefined, supportRef: undefined, executionId: undefined },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.click(canvas.getByText(SUMMARY));
    await expect(canvas.getByText(/No error reference is available/)).toBeVisible();
    await expect(canvas.queryByRole('button')).not.toBeInTheDocument();
  },
};
