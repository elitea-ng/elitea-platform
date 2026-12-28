import { createContext, useContext, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Meta, StoryObj } from '@storybook/react-vite';
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router';
import { expect, fn, userEvent, within } from 'storybook/test';

import { SettingsDrawer, type SettingsSection } from '.';

const sections: SettingsSection[] = [
  {
    id: 'project',
    section: 'Project',
    tabs: [
      { id: 'project-general', label: 'General' },
      { id: 'users', label: 'Members' },
      { id: 'model-configuration', label: 'AI Providers' },
    ],
  },
  {
    id: 'build',
    section: 'Build and connect',
    tabs: [
      { id: 'secrets', label: 'Secrets' },
      { id: 'webhooks', label: 'Webhooks' },
      { id: 'action-rules', label: 'Action rules' },
    ],
  },
  {
    id: 'personal',
    section: 'Personal',
    tabs: [
      { id: 'preferences', label: 'Profile and preferences' },
      { id: 'tokens', label: 'Personal tokens' },
      { id: 'privacy', label: 'Privacy' },
    ],
  },
];

const Content = createContext<ReactNode>(null);

/** The router stays the same when a control of the story changes, so the page reads its content each time. */
function Page() {
  return useContext(Content);
}

/** The menu reads the open tab from the address, so each story has a router in memory. */
function AtAddress({ path, children }: { readonly path: string; readonly children: ReactNode }) {
  const [router] = useState(() => {
    const root = createRootRoute();
    const settings = createRoute({ getParentRoute: () => root, path: '/settings/$', component: Page });
    return createRouter({
      routeTree: root.addChildren([settings]),
      history: createMemoryHistory({ initialEntries: [path] }),
    });
  });
  // The router of the app is registered as the type, and this is another one.
  return (
    <Content value={children}>
      <RouterProvider router={router as never} />
    </Content>
  );
}

const meta = {
  title: 'shared/ui/SettingsDrawer',
  component: SettingsDrawer,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
  args: { sections, onItemClick: fn() },
  render: (args) => (
    <AtAddress path="/settings/secrets">
      <Box sx={{ height: '30rem' }}>
        <SettingsDrawer {...args} />
      </Box>
    </AtAddress>
  ),
} satisfies Meta<typeof SettingsDrawer>;

export default meta;
type Story = StoryObj<typeof meta>;

/** One row is the open page, and assistive technology hears it. */
export const Default: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(await canvas.findByRole('button', { name: 'Secrets' })).toHaveAttribute('aria-current', 'page');
    const open = canvas.getAllByRole('button').filter((row) => row.hasAttribute('aria-current'));
    await expect(open).toHaveLength(1);
  },
};

/** Each group is a heading, so a screen reader can move from group to group. */
export const GroupsAreHeadings: Story = {
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const names = (await canvas.findAllByRole('heading', { level: 2 })).map((heading) => heading.textContent);
    await expect(names).toEqual(['Project', 'Build and connect', 'Personal']);
  },
};

export const OpensByKeyboard: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await canvas.findByRole('button', { name: 'General' });
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'General' })).toHaveFocus();
    await userEvent.tab();
    await expect(canvas.getByRole('button', { name: 'Members' })).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    await expect(args.onItemClick).toHaveBeenCalledWith('users');
  },
};

/** A page inside a tab keeps the row of the tab open: here, a new personal token. */
export const PageInsideATab: Story = {
  render: (args) => (
    <AtAddress path="/settings/create-personal-token">
      <Box sx={{ height: '30rem' }}>
        <SettingsDrawer {...args} />
      </Box>
    </AtAddress>
  ),
  play: async ({ canvasElement }) => {
    const row = await within(canvasElement).findByRole('button', { name: 'Personal tokens' });
    await expect(row).toHaveAttribute('aria-current', 'page');
  },
};

/** The desktop app shows the settings in a dialog: compact rows, and section names in sentence case. */
export const Desktop: Story = {
  args: { variant: 'native' },
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await expect(await canvas.findByText('Project')).toBeVisible();
    await expect(canvas.queryByText('PROJECT')).not.toBeInTheDocument();
    await expect(canvas.getByRole('button', { name: 'Secrets' })).toHaveAttribute('aria-current', 'page');
  },
};

/** More rows than the height: the rows scroll, and the title stays. */
export const LowWindow: Story = {
  render: (args) => (
    <AtAddress path="/settings/secrets">
      <Box sx={{ height: '15rem' }}>
        <SettingsDrawer {...args} />
      </Box>
    </AtAddress>
  ),
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const last = await canvas.findByRole('button', { name: 'Privacy' });
    const title = canvas.getByText('Settings');
    const top = title.getBoundingClientRect().top;
    let rows = last.parentElement;
    while (rows && getComputedStyle(rows).overflowY !== 'auto') rows = rows.parentElement;
    if (!rows) throw new Error('the rows must be in a scroll container');
    await expect(rows.scrollHeight).toBeGreaterThan(rows.clientHeight);
    last.scrollIntoView();
    await expect(rows.scrollTop).toBeGreaterThan(0);
    await expect(last.getBoundingClientRect().bottom).toBeLessThanOrEqual(rows.getBoundingClientRect().bottom + 1);
    await expect(title.getBoundingClientRect().top).toBe(top);
  },
};
