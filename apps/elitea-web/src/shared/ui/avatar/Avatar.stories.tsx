import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import { useColorScheme } from '@mui/material/styles';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, waitFor, within } from 'storybook/test';

import { Avatar, type AvatarSize } from '.';

// A local image fixture keeps the photo branch independent of a remote host.
const portrait = `data:image/svg+xml,${encodeURIComponent(
  '<svg xmlns="http://www.w3.org/2000/svg" width="128" height="128" viewBox="0 0 128 128"><circle cx="64" cy="44" r="24"/><path d="M16 128v-12a48 48 0 0 1 96 0v12Z"/></svg>',
)}`;

const sizes: readonly AvatarSize[] = [20, 24, 28, 32, 36, 44, 64];

// The shared preview provides the theme but has no scheme toolbar.
function SchemePreview({ children }: { readonly children: ReactNode }) {
  const { mode, setMode } = useColorScheme();
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', alignItems: 'flex-start', gap: 2 }}>
      <Box sx={{ display: 'flex', gap: 1 }}>
        <Button
          aria-pressed={mode === 'light'}
          onClick={() => {
            setMode('light');
          }}
        >
          Light
        </Button>
        <Button
          aria-pressed={mode === 'dark'}
          onClick={() => {
            setMode('dark');
          }}
        >
          Dark
        </Button>
      </Box>
      {children}
    </Box>
  );
}

const meta = {
  title: 'shared/ui/Avatar',
  component: Avatar,
  parameters: { a11y: { test: 'error' } },
  decorators: [
    (Story) => (
      <SchemePreview>
        <Story />
      </SchemePreview>
    ),
  ],
  args: { name: 'Ada Lovelace', size: 32 },
} satisfies Meta<typeof Avatar>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Sizes: Story = {
  render: (args) => (
    <Box sx={{ display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 2 }}>
      {sizes.map((size) => (
        <Avatar key={size} {...args} size={size} />
      ))}
    </Box>
  ),
};

export const Photo: Story = {
  args: { src: portrait, alt: 'Ada Lovelace' },
  play: async ({ canvasElement }) => {
    const image = within(canvasElement).getByRole('img', { name: 'Ada Lovelace' });
    await waitFor(() => expect(image).toHaveProperty('naturalWidth', 128));
  },
};

export const FailedPhoto: Story = {
  args: { src: 'data:image/png;base64,broken', alt: 'Ada Lovelace' },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(await canvas.findByText('AL')).toBeVisible();
    await expect(canvas.getAllByRole('img', { name: 'Ada Lovelace' })).toHaveLength(1);
    await expect(canvas.getByRole('img', { name: 'Ada Lovelace' }).tagName).toBe('DIV');
  },
};

export const OneWordName: Story = { args: { name: 'Ada' } };
export const TwoWordName: Story = {};
export const ExtraSpaces: Story = { args: { name: '  Ada   Lovelace  ' } };
export const LongName: Story = { args: { name: 'Augusta Ada Lovelace' } };
export const EmptyName: Story = { args: { name: '' } };
export const Deleted: Story = { args: { deleted: true, src: portrait } };
export const Rounded: Story = { args: { shape: 'rounded' } };
export const Named: Story = { args: { alt: 'Ada Lovelace' } };
export const Decorative: Story = {};
