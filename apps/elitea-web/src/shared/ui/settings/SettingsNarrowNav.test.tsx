import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import type { SettingsSection } from './SettingsDrawer';
import { SettingsNarrowNav } from './SettingsNarrowNav';

const SECTIONS: SettingsSection[] = [
  { id: 'project', section: 'Project', tabs: [{ id: 'secrets', label: 'Secrets' }] },
  { id: 'personal', section: 'Personal', tabs: [{ id: 'tokens', label: 'Personal tokens' }] },
];

function mount(onItemClick = vi.fn()) {
  const root = createRootRoute();
  const page = createRoute({
    getParentRoute: () => root,
    path: '/settings/$tab',
    component: () => <SettingsNarrowNav sections={SECTIONS} currentLabel="Secrets" onItemClick={onItemClick} />,
  });
  const router = createRouter({
    routeTree: root.addChildren([page]),
    history: createMemoryHistory({ initialEntries: ['/settings/secrets'] }),
  });
  renderWithTheme(<RouterProvider router={router as never} />);
  return onItemClick;
}

describe('SettingsNarrowNav', () => {
  it('is a disclosure that names the open row and keeps the menu folded', async () => {
    mount();
    const button = await screen.findByRole('button', { name: 'Settings: Secrets' });
    expect(button).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByRole('heading', { name: 'Personal' })).not.toBeInTheDocument();
  });

  it('unfolds with the same groups as headings, and folds again after a choice', async () => {
    const user = userEvent.setup();
    const onItemClick = mount();
    const button = await screen.findByRole('button', { name: 'Settings: Secrets' });
    await user.click(button);
    expect(button).toHaveAttribute('aria-expanded', 'true');
    expect(screen.getAllByRole('heading', { level: 2 }).map((heading) => heading.textContent)).toEqual(['Project', 'Personal']);
    await user.click(screen.getByRole('button', { name: 'Personal tokens' }));
    expect(onItemClick).toHaveBeenCalledWith('tokens');
    expect(button).toHaveAttribute('aria-expanded', 'false');
  });

  it('opens from the keyboard', async () => {
    const user = userEvent.setup();
    mount();
    await screen.findByRole('button', { name: 'Settings: Secrets' });
    await user.tab();
    await user.keyboard('{Enter}');
    expect(screen.getByRole('button', { name: 'Settings: Secrets' })).toHaveAttribute('aria-expanded', 'true');
  });
});
