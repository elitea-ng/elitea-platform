import { useState } from 'react';

import AddIcon from '@mui/icons-material/Add';
import DeleteOutlinedIcon from '@mui/icons-material/DeleteOutlined';
import MicNoneIcon from '@mui/icons-material/MicNone';
import StopIcon from '@mui/icons-material/Stop';
import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, waitFor, within } from 'storybook/test';

import { MenuRow, MenuRowIcon, MenuRowText } from '../native-menu';
import { ComposerIconButton, ComposerMoreMenu, ComposerPicker, ComposerRow, ComposerSendButton } from '.';

interface DemoProps {
  /** The names in the model menu; the first one is chosen. */
  readonly models: readonly string[];
  /** The message box has text. */
  readonly canSend: boolean;
  /** An answer is in progress: Stop is in the place of Send. */
  readonly answering?: boolean;
  /** An administrator turned the voice off. */
  readonly voiceOff?: boolean;
  readonly onSend: () => void;
  readonly onClear: () => void;
}

/** The footer of the message box, as the chat puts its parts together. */
function Demo({ models, canSend, answering = false, voiceOff = false, onSend, onClear }: DemoProps) {
  const [model, setModel] = useState(models[0]);
  const [recording, setRecording] = useState(false);
  return (
    <ComposerRow
      leading={
        <>
          <ComposerIconButton label="Attach a file">
            <AddIcon />
          </ComposerIconButton>
          <ComposerPicker label="Model" value={model}>
            {(close) =>
              models.map((name) => (
                <MenuRow
                  key={name}
                  role="menuitemradio"
                  aria-checked={name === model}
                  onClick={() => {
                    setModel(name);
                    close();
                  }}
                >
                  <MenuRowText>{name}</MenuRowText>
                </MenuRow>
              ))
            }
          </ComposerPicker>
          <ComposerMoreMenu>
            {(close) => (
              <MenuRow
                onClick={() => {
                  onClear();
                  close();
                }}
              >
                <MenuRowIcon>
                  <DeleteOutlinedIcon />
                </MenuRowIcon>
                <MenuRowText>Clear chat history…</MenuRowText>
              </MenuRow>
            )}
          </ComposerMoreMenu>
        </>
      }
      trailing={
        <>
          <ComposerIconButton
            label={voiceOff ? 'An administrator turned the voice off' : 'Dictate'}
            pressed={recording}
            disabled={voiceOff}
            onClick={() => {
              setRecording((value) => !value);
            }}
          >
            <MicNoneIcon />
          </ComposerIconButton>
          <ComposerSendButton
            label={answering ? 'Stop' : 'Send'}
            disabled={!canSend}
            onClick={onSend}
            icon={answering ? <StopIcon /> : undefined}
          />
        </>
      }
    />
  );
}

const meta = {
  title: 'shared/ui/NativeComposer',
  component: Demo,
  parameters: { a11y: { test: 'error' } },
  args: { models: ['Claude Opus', 'Claude Haiku'], canSend: true, onSend: fn(), onClear: fn() },
  decorators: [
    (Story) => (
      // The menus open above the row.
      <Box sx={{ maxWidth: '30rem', paddingTop: 20 }}>
        <Story />
      </Box>
    ),
  ],
} satisfies Meta<typeof Demo>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('button', { name: 'Model: Claude Opus' })).toBeVisible();
    const dictate = canvas.getByRole('button', { name: 'Dictate' });
    await expect(dictate).toHaveAttribute('aria-pressed', 'false');
    await userEvent.click(dictate);
    await expect(dictate).toHaveAttribute('aria-pressed', 'true');
    await userEvent.click(canvas.getByRole('button', { name: 'Send' }));
    await expect(args.onSend).toHaveBeenCalledTimes(1);
  },
};

export const ModelByKeyboard: Story = {
  play: async ({ canvasElement }) => {
    const body = within(canvasElement.ownerDocument.body);
    const picker = body.getByRole('button', { name: 'Model: Claude Opus' });
    await userEvent.tab();
    await expect(body.getByRole('button', { name: 'Attach a file' })).toHaveFocus();
    await userEvent.tab();
    await expect(picker).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    const menu = within(await body.findByRole('menu', { name: 'Model' }));
    await waitFor(() => expect(menu.getByRole('menuitemradio', { name: 'Claude Opus' })).toHaveFocus());
    await userEvent.keyboard('{ArrowDown}{Enter}');
    await waitFor(() => expect(body.queryByRole('menu')).not.toBeInTheDocument());
    await expect(body.getByRole('button', { name: 'Model: Claude Haiku' })).toHaveFocus();
  },
};

/** The controls of less use are behind the three dots. */
export const MoreMenu: Story = {
  play: async ({ canvasElement, args }) => {
    const body = within(canvasElement.ownerDocument.body);
    await userEvent.click(body.getByRole('button', { name: 'More' }));
    const menu = within(await body.findByRole('menu', { name: 'More' }));
    await userEvent.click(menu.getByRole('menuitem', { name: 'Clear chat history…' }));
    await expect(args.onClear).toHaveBeenCalledTimes(1);
  },
};

/** Nothing to send yet, and the voice is off: both buttons are disabled, and the tooltip still says why. */
export const Unavailable: Story = {
  args: { canSend: false, voiceOff: true },
  play: async ({ canvasElement }) => {
    const body = within(canvasElement.ownerDocument.body);
    await expect(body.getByRole('button', { name: 'Send' })).toBeDisabled();
    const voice = body.getByRole('button', { name: 'An administrator turned the voice off' });
    await expect(voice).toBeDisabled();
    if (voice.parentElement === null) throw new Error('the button has no wrapper');
    await userEvent.hover(voice.parentElement);
    await expect(await body.findByRole('tooltip')).toHaveTextContent('An administrator turned the voice off');
  },
};

export const Answering: Story = {
  args: { answering: true },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('button', { name: 'Stop' })).toBeEnabled();
    await expect(canvas.queryByRole('button', { name: 'Send' })).not.toBeInTheDocument();
  },
};

/** A narrow window cuts the name of the model. Send stays in the row. */
export const Narrow: Story = {
  args: { models: ['Claude Opus with the long context window'] },
  decorators: [
    (Story) => (
      <Box data-testid="window" sx={{ width: '14rem' }}>
        <Story />
      </Box>
    ),
  ],
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const label = canvas.getByText('Claude Opus with the long context window');
    await expect(label.scrollWidth).toBeGreaterThan(label.clientWidth);
    const right = canvas.getByTestId('window').getBoundingClientRect().right;
    await expect(canvas.getByRole('button', { name: 'Send' }).getBoundingClientRect().right).toBeLessThanOrEqual(right);
  },
};
