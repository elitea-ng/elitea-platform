import { useState } from 'react';

import Button from '@mui/material/Button';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import { NoticeToast } from '.';

const meta = {
  title: 'shared/ui/NoticeToast',
  component: NoticeToast,
  parameters: { a11y: { test: 'error' } },
  args: {
    message: 'Skill copied',
    onClose: fn(),
  },
} satisfies Meta<typeof NoticeToast>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('alert')).toHaveTextContent('Skill copied');
    // A click elsewhere on the page leaves the notice open. MUI listens for such a click one timer after the mount:
    // an earlier click would prove nothing.
    await new Promise((resolve) => {
      setTimeout(resolve, 50);
    });
    await userEvent.click(canvasElement);
    await expect(args.onClose).not.toHaveBeenCalled();
  },
};

export const ClosesByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    await userEvent.tab();
    await expect(within(canvasElement).getByRole('button', { name: 'Close' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onClose).toHaveBeenCalledTimes(1);
  },
};

/** Two owners of a notice on one page, each with its own state. */
function TwoNotices() {
  const [first, setFirst] = useState<string | undefined>('Toolkit saved');
  const [second, setSecond] = useState<string>();
  return (
    <>
      <Button
        onClick={() => {
          setSecond('Link copied');
        }}
      >
        Copy link
      </Button>
      <NoticeToast
        message={first}
        onClose={() => {
          setFirst(undefined);
        }}
        testId="first"
      />
      <NoticeToast
        message={second}
        onClose={() => {
          setSecond(undefined);
        }}
        testId="second"
      />
    </>
  );
}

export const NewNoticeReplacesTheOpenOne: Story = {
  render: () => <TwoNotices />,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByTestId('first')).toHaveTextContent('Toolkit saved');
    await userEvent.click(canvas.getByRole('button', { name: 'Copy link' }));
    await expect(canvas.getByTestId('second')).toHaveTextContent('Link copied');
    await waitFor(() => expect(canvas.queryByTestId('first')).not.toBeInTheDocument());
  },
};
