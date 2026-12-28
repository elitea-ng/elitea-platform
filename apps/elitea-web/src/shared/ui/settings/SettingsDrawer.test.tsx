import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from '@tanstack/react-router';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { SettingsDrawer, type SettingsSection } from './SettingsDrawer';
import { ICON_COMPONENTS } from './settingsIcons';

const SECTIONS: SettingsSection[] = [
  {
    id: 'project',
    section: 'Project',
    tabs: [
      { id: 'model-configuration', label: 'AI Providers' },
      { id: 'secrets', label: 'Secrets' },
    ],
  },
  {
    id: 'personal',
    section: 'Personal',
    tabs: [
      { id: 'tokens', label: 'Personal Tokens' },
      { id: 'preferences', label: 'Profile and preferences' },
    ],
  },
];

/** Every row the menu can draw: one entry per id in the icon map. */
const EVERY_TAB_ID = Object.keys(ICON_COMPONENTS);

/**
 * `SettingsDrawer` reads `useLocation`, so it needs a router. The drawer is
 * mounted at /settings/secrets, which makes "Secrets" the active tab.
 */
function renderDrawer(onItemClick = vi.fn(), variant: 'web' | 'native' = 'web') {
  const rootRoute = createRootRoute();
  const settingsRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: '/settings/$tab',
    component: () => (
      <SettingsDrawer
        sections={SECTIONS}
        onItemClick={onItemClick}
        variant={variant}
      />
    ),
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([settingsRoute]),
    history: createMemoryHistory({ initialEntries: ['/settings/secrets'] }),
  });
  renderWithTheme(<RouterProvider router={router as never} />);
  return { onItemClick };
}

describe('SettingsDrawer', () => {
  /**
   * A REAL BUTTON, NOT A DIV WITH onClick. Every item was a plain
   * `<Box onClick>` — a <div> with no role, no tabindex and no href — so a
   * keyboard reached none of them and assistive technology read all eleven
   * labels, "Log out" included, as plain text. That is what the accessibility
   * tree of a live deployment reported.
   */
  it('renders every menu item as a real button', async () => {
    renderDrawer();
    for (const label of ['AI Providers', 'Secrets', 'Personal Tokens', 'Profile and preferences']) {
      expect(await screen.findByRole('button', { name: label })).toBeInTheDocument();
    }
  });

  it('draws every group as a heading and its rows inside a labelled group', async () => {
    renderDrawer();
    const headings = await screen.findAllByRole('heading', { level: 2 });
    expect(headings.map((heading) => heading.textContent)).toEqual(['Project', 'Personal']);
    const group = screen.getByRole('region', { name: 'Project' });
    expect(group).toContainElement(screen.getByRole('button', { name: 'Secrets' }));
  });

  it('marks the active item with aria-current, and no other item', async () => {
    renderDrawer();
    const active = await screen.findByRole('button', { name: 'Secrets' });
    expect(active).toHaveAttribute('aria-current', 'page');
    expect(screen.getByRole('button', { name: 'AI Providers' })).not.toHaveAttribute('aria-current');
    expect(screen.getByRole('button', { name: 'Profile and preferences' })).not.toHaveAttribute('aria-current');
  });

  /**
   * ONE GLYPH PER ROW, and the fallback must not be answering for a live tab.
   *
   * The assertion is on the RENDERED markup rather than on the map: two map
   * entries that point at the same glyph would still pass a map-shaped test.
   */
  it('gives every settings tab its own icon', async () => {
    const sections: SettingsSection[] = [
      { id: 'all', section: 'ALL', tabs: EVERY_TAB_ID.map((id) => ({ id, label: id })) },
    ];
    const rootRoute = createRootRoute();
    const settingsRoute = createRoute({
      getParentRoute: () => rootRoute,
      path: '/settings/$tab',
      component: () => <SettingsDrawer sections={sections} />,
    });
    const router = createRouter({
      routeTree: rootRoute.addChildren([settingsRoute]),
      history: createMemoryHistory({ initialEntries: ['/settings/secrets'] }),
    });
    renderWithTheme(<RouterProvider router={router as never} />);

    await screen.findByRole('button', { name: EVERY_TAB_ID[0]! });
    const paths = EVERY_TAB_ID.map((id) => {
      const button = screen.getByRole('button', { name: id });
      const path = button.querySelector('svg path');
      return path?.getAttribute('d') ?? '';
    });
    for (const [index, d] of paths.entries()) {
      expect(d, `tab ${EVERY_TAB_ID[index]} rendered no icon`).not.toBe('');
    }
    // No two rows draw the same glyph, and none falls back to a shared one.
    expect(new Set(paths).size).toBe(EVERY_TAB_ID.length);
  });

  it('activates an item from the keyboard alone', async () => {
    const user = userEvent.setup();
    const { onItemClick } = renderDrawer();
    const tokens = await screen.findByRole('button', { name: 'Personal Tokens' });

    tokens.focus();
    expect(tokens).toHaveFocus();
    await user.keyboard('{Enter}');

    await waitFor(() => {
      expect(onItemClick).toHaveBeenCalledWith('tokens');
    });
  });

  it('in the desktop look, names sections as captions and keeps the rows working', async () => {
    const user = userEvent.setup();
    const { onItemClick } = renderDrawer(vi.fn(), 'native');
    expect(await screen.findByText('Project')).toBeInTheDocument();
    expect(screen.getByText('Personal')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Secrets' })).toHaveAttribute('aria-current', 'page');
    await user.click(screen.getByRole('button', { name: 'Profile and preferences' }));
    expect(onItemClick).toHaveBeenCalledWith('preferences');
  });
});
