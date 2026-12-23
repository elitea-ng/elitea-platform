import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, fn, userEvent, within } from 'storybook/test';

import { BaseBtn } from '../BaseBtn';
import { PageChromeProvider, useShellCrumbs } from '../page-chrome';

import { DrawerPage, DrawerPageHeader } from '.';

const meta = {
  title: 'shared/ui/DrawerPage',
  component: DrawerPageHeader,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
  args: { title: 'Secrets', showBorder: true },
  render: (args) => (
    <Box sx={{ height: '20rem' }}>
      <DrawerPage>
        <DrawerPageHeader {...args} />
        <Typography variant="bodyMedium" sx={{ padding: 3 }}>
          The content of the page.
        </Typography>
      </DrawerPage>
    </Box>
  ),
} satisfies Meta<typeof DrawerPageHeader>;

export default meta;
type Story = StoryObj<typeof meta>;

/** No shell around the page, as in the desktop dialog: the bar has the title. */
export const TitleOnly: Story = {
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getByRole('heading', { level: 1, name: 'Secrets' })).toBeVisible();
  },
};

/** All that the bar can hold. The list behind it filters on each key, with no delay. */
export const WithSearchAndActions: Story = {
  args: {
    showSearchInput: true,
    showAddButton: true,
    extraContent: <BaseBtn variant="secondary">Export</BaseBtn>,
    slotProps: {
      searchInput: { search: '', onChangeSearch: fn(), placeholder: 'Search secrets' },
      addButton: { onAdd: fn(), tooltip: 'Add a secret' },
    },
  },
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await userEvent.tab();
    await expect(canvas.getByRole('textbox', { name: 'Search' })).toHaveFocus();
    await userEvent.keyboard('k');
    await expect(args.slotProps?.searchInput?.onChangeSearch).toHaveBeenCalledWith('k');
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'Export' })).toHaveFocus();
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'Add a secret' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.slotProps?.addButton?.onAdd).toHaveBeenCalledTimes(1);
  },
};

/** The title row of a shell, cut to the names that the page gives it. */
function ShellTitle() {
  const names = ['Settings', ...useShellCrumbs().map(({ label }) => label)];
  return (
    <Typography component="h1" variant="headingMedium">
      {names.join(' / ')}
    </Typography>
  );
}

/** The shell has the title, and the page has no controls: no empty bar stays over the content. */
export const InsideAShell: Story = {
  decorators: [
    (Story) => (
      <PageChromeProvider>
        <ShellTitle />
        <Story />
      </PageChromeProvider>
    ),
  ],
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await canvas.findByRole('heading', { level: 1, name: 'Settings / Secrets' });
    await expect(canvas.getAllByRole('heading', { level: 1 })).toHaveLength(1);
    const content = canvas.getByText('The content of the page.');
    await expect(content.parentElement?.firstElementChild).toBe(content);
  },
};
