import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { RailAuthorCardView, RailTagsPanelView, RailTrendingAuthorsView } from '.';

const meta = {
  title: 'shared/ui/EntityRail',
  component: RailTagsPanelView,
  parameters: { a11y: { test: 'error' } },
  args: {
    tags: [
      { id: '00000001-0000-4000-8001-000000000000', name: 'analysis' },
      { id: '00000002-0000-4000-8001-000000000000', name: 'legal' },
      { id: '00000003-0000-4000-8001-000000000000', name: 'release' },
      { id: '00000004-0000-4000-8001-000000000000', name: 'confluence', label: 'Confluence pages' },
    ],
    selectedTags: [],
    onToggleTag: fn(),
    onClearTags: fn(),
    isLoading: false,
    isError: false,
  },
  // The width and the direction of the side panel.
  decorators: [
    (Story) => (
      <Box sx={{ width: '18rem', display: 'flex', flexDirection: 'column' }}>
        <Story />
      </Box>
    ),
  ],
} satisfies Meta<typeof RailTagsPanelView>;

export default meta;
type Story = StoryObj<typeof meta>;

/** A tag can have a label that is not its name. With nothing chosen there is nothing to clear. */
export const Tags: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await userEvent.click(canvas.getByRole('button', { name: 'Confluence pages' }));
    await expect(args.onToggleTag).toHaveBeenCalledWith('confluence');
    await expect(canvas.queryByRole('button', { name: 'Clear all' })).not.toBeInTheDocument();
  },
};

/** The chosen tags come first and say that they are on. */
export const SelectedTagsByKeyboard: Story = {
  args: { selectedTags: ['release', 'legal'] },
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    const chips = canvas.getAllByRole('button', { pressed: true });
    await expect(chips.map((chip) => chip.textContent)).toEqual(['release', 'legal']);
    await expect(canvas.getAllByRole('button').map((button) => button.textContent)).toEqual([
      '',
      'release',
      'legal',
      'analysis',
      'Confluence pages',
    ]);
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'Clear all' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onClearTags).toHaveBeenCalledOnce();
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'release' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onToggleTag).toHaveBeenCalledWith('release');
  },
};

export const TagsLoading: Story = {
  args: { tags: [], isLoading: true },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getAllByTestId('entity-rail-tag-skeleton')).toHaveLength(10);
    await expect(canvas.queryByText('No tags to display.')).not.toBeInTheDocument();
  },
};

export const TagsFailed: Story = {
  args: { tags: [], isError: true },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByText('Failed to load.')).toBeVisible();
  },
};

export const NoTags: Story = {
  args: { tags: [] },
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByText('No tags to display.')).toBeVisible();
  },
};

export const Author: Story = {
  render: () => (
    <RailAuthorCardView name="Maria Novak" statistic={{ kind: 'agents', value: 12, published: 3 }} isLoading={false} />
  ),
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('Maria Novak')).toBeVisible();
    await expect(canvas.getByText('MN')).toBeVisible();
    await expect(canvas.getByTestId('entity-rail-author-total')).toHaveTextContent('Agents:12');
    await expect(canvas.getByTestId('entity-rail-author-published')).toHaveTextContent('Published:3');
  },
};

/** Toolkits are not published, so the card has no such count. The indexes have a line of their own. */
export const AuthorOfToolkits: Story = {
  render: () => (
    <RailAuthorCardView
      name="Maria Novak"
      statistic={{ kind: 'toolkits', value: 5 }}
      indexesTotal={2}
      isLoading={false}
    />
  ),
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByTestId('entity-rail-author-total')).toHaveTextContent('Toolkits:5');
    await expect(canvas.getByTestId('entity-rail-author-indexes')).toHaveTextContent('Indexes:2');
    await expect(canvas.queryByTestId('entity-rail-author-published')).not.toBeInTheDocument();
  },
};

export const AuthorLoading: Story = {
  render: () => <RailAuthorCardView name="" isLoading />,
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByTestId('entity-rail-author-skeleton')).toBeVisible();
  },
};

const authors = [
  { id: '00000001-0000-4000-8001-000000000000', name: 'Maria Novak', email: 'maria.novak@example.com' },
  { id: '00000002-0000-4000-8001-000000000000', name: 'Jan Kowal', email: 'jan.kowal@example.com' },
];

export const TrendingAuthors: Story = {
  render: () => <RailTrendingAuthorsView authors={authors} isLoading={false} isError={false} />,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('Trending Authors')).toBeVisible();
    const rows = canvas.getAllByRole('listitem');
    await expect(rows.map((row) => row.textContent)).toEqual([
      'MMaria Novakmaria.novak@example.com',
      'JJan Kowaljan.kowal@example.com',
    ]);
  },
};

export const TrendingAuthorsLoading: Story = {
  render: () => <RailTrendingAuthorsView authors={[]} isLoading isError={false} />,
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getAllByTestId('entity-rail-trending-author-skeleton')).toHaveLength(3);
  },
};

export const TrendingAuthorsFailed: Story = {
  render: () => <RailTrendingAuthorsView authors={[]} isLoading={false} isError />,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('Failed to load.')).toBeVisible();
    await expect(canvas.queryByText('No authors to display.')).not.toBeInTheDocument();
  },
};

export const NoTrendingAuthors: Story = {
  render: () => <RailTrendingAuthorsView authors={[]} isLoading={false} isError={false} />,
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByText('No authors to display.')).toBeVisible();
  },
};
