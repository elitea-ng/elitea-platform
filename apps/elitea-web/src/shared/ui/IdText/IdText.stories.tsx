import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { IdText } from '.';

const GUID = '254d24d7-d582-43db-8eba-218657890e39';

const meta = {
  title: 'shared/ui/IdText',
  component: IdText,
  parameters: { a11y: { test: 'error' } },
  args: { id: GUID },
} satisfies Meta<typeof IdText>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Default: Story = {};

export const Short: Story = {
  args: { short: true },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByText('254d24d7…')).toBeInTheDocument();
  },
};

export const Named: Story = { args: { name: 'Default Project' } };

export const WithCopy: Story = { args: { copy: true } };

export const NarrowColumn: Story = {
  args: { copy: true },
  decorators: [
    (Story) => (
      <div style={{ width: '9rem' }}>
        <Story />
      </div>
    ),
  ],
};
