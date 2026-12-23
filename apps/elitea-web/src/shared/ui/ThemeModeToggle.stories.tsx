import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, userEvent, waitFor, within } from 'storybook/test';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { setNativeTransport } from '@/shared/api/nativeTransport';

import ThemeModeToggle from './ThemeModeToggle';

const saved: unknown[] = [];

/** The settings of the user, with no server: each saved choice goes to `saved`. The theme of the browser comes back after the story. */
function keepChoices(): () => void {
  const mode = localStorage.getItem('mui-mode');
  // The start is the default theme of Storybook, not the last choice.
  localStorage.removeItem('mui-mode');
  configureGeneratedClient({ baseUrl: '/api/v2' });
  saved.length = 0;
  setNativeTransport({
    accessToken: () => Promise.resolve(undefined),
    refresh: () => Promise.resolve('unavailable'),
    signOut: () => undefined,
    fetch: async (input, init) => {
      const text = await new Request(input, init).text();
      if (text !== '') saved.push(JSON.parse(text));
      return Response.json({});
    },
  });
  return () => {
    setNativeTransport(undefined);
    resetGeneratedClient();
    if (mode === null) localStorage.removeItem('mui-mode');
    else localStorage.setItem('mui-mode', mode);
  };
}

const meta = {
  title: 'shared/ui/ThemeModeToggle',
  component: ThemeModeToggle,
  parameters: { a11y: { test: 'error' } },
  beforeEach: keepChoices,
} satisfies Meta<typeof ThemeModeToggle>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ canvasElement }) => {
    const group = within(within(canvasElement).getByRole('group', { name: 'Theme' }));
    const buttons = group.getAllByRole('button');
    await expect(buttons.map((button) => button.textContent)).toEqual(['System', 'Dark', 'Light']);
    await expect(group.getByRole('button', { pressed: true })).toHaveTextContent('Dark');
    // The three buttons have one width.
    const widths = new Set(buttons.map((button) => Math.round(button.getBoundingClientRect().width)));
    await expect(widths.size).toBe(1);
  },
};

/** The arrow keys go through the buttons. The page changes at once, and the choice is saved for the other clients of the user. */
export const SwitchesByKeyboard: Story = {
  play: async ({ canvasElement }) => {
    const [system, dark, light] = within(canvasElement).getAllByRole('button');
    if (!system || !dark || !light) throw new Error('the toggle must have three buttons');
    const before = getComputedStyle(canvasElement.ownerDocument.body).backgroundColor;
    try {
      await userEvent.tab();
      await expect(system).toHaveFocus();
      await userEvent.keyboard('{ArrowRight}');
      await expect(dark).toHaveFocus();
      await userEvent.keyboard('{ArrowRight}');
      await expect(light).toHaveFocus();
      await userEvent.keyboard('{Enter}');
      await waitFor(() => expect(light).toHaveAttribute('aria-pressed', 'true'));
      await expect(dark).toHaveAttribute('aria-pressed', 'false');
      await waitFor(() => expect(getComputedStyle(canvasElement.ownerDocument.body).backgroundColor).not.toBe(before));
      // The code that saves is loaded on demand.
      await waitFor(() => expect(saved).toEqual([{ theme_mode: 'light' }]), { timeout: 5000 });
      // Back to dark, or the other stories are light after a reload of the page.
      await userEvent.keyboard('{ArrowLeft}{Enter}');
      await waitFor(() => expect(getComputedStyle(canvasElement.ownerDocument.body).backgroundColor).toBe(before));
      await waitFor(() => expect(saved).toEqual([{ theme_mode: 'light' }, { theme_mode: 'dark' }]));
    } finally {
      // Also after a failure, or the other stories are light.
      if (dark.getAttribute('aria-pressed') !== 'true') await userEvent.click(dark);
    }
  },
};

/** In a narrow panel the buttons share the width and have no icons. */
export const FullWidth: Story = {
  args: { fullWidth: true },
  decorators: [
    (Story) => (
      <Box sx={{ width: '13.75rem' }}>
        <Story />
      </Box>
    ),
  ],
  play: async ({ canvasElement }) => {
    const group = within(canvasElement).getByRole('group', { name: 'Theme' });
    await expect(group.querySelector('svg')).toBeNull();
    await expect(Math.round(group.getBoundingClientRect().width)).toBe(220);
    for (const button of within(group).getAllByRole('button')) {
      await expect(button.scrollWidth).toBeLessThanOrEqual(button.clientWidth);
      await expect(button.getBoundingClientRect().right).toBeLessThanOrEqual(group.getBoundingClientRect().right + 1);
    }
  },
};
