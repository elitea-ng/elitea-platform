import type { Meta, StoryObj } from '@storybook/react-vite';
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import { expect, fn, userEvent, within } from 'storybook/test';

import type { SettingsSection } from './SettingsDrawer';
import { SettingsNarrowNav } from './SettingsNarrowNav';

const sections: SettingsSection[] = [
  { id: 'project', section: 'Project', tabs: [{ id: 'project-general', label: 'General' }, { id: 'secrets', label: 'Secrets' }] },
  { id: 'personal', section: 'Personal', tabs: [{ id: 'tokens', label: 'Personal tokens' }] },
];

const meta = {
  title: 'shared/ui/SettingsNarrowNav',
  component: SettingsNarrowNav,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
  args: { sections, currentLabel: 'Secrets', onItemClick: fn() },
  render: (args) => {
    const root = createRootRoute();
    const page = createRoute({ getParentRoute: () => root, path: '/settings/$tab', component: () => <SettingsNarrowNav {...args} /> });
    const router = createRouter({ routeTree: root.addChildren([page]), history: createMemoryHistory({ initialEntries: ['/settings/secrets'] }) });
    return <RouterProvider router={router as never} />;
  },
} satisfies Meta<typeof SettingsNarrowNav>;

export default meta;
type Story = StoryObj<typeof meta>;

export const Folded: Story = {
  play: async ({ canvasElement }) => {
    await expect(await within(canvasElement).findByRole('button', { name: 'Settings: Secrets' })).toHaveAttribute('aria-expanded', 'false');
  },
};

export const Unfolded: Story = {
  play: async ({ canvasElement, args }) => {
    const canvas = within(canvasElement);
    await userEvent.click(await canvas.findByRole('button', { name: 'Settings: Secrets' }));
    await expect(canvas.getByRole('heading', { name: 'Personal' })).toBeVisible();
    await userEvent.click(canvas.getByRole('button', { name: 'Personal tokens' }));
    await expect(args.onItemClick).toHaveBeenCalledWith('tokens');
  },
};
