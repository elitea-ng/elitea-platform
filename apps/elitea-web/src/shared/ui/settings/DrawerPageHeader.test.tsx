import type { ReactNode } from 'react';

import { fireEvent, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme } from '../lib/testTheme';
import { PageChromeProvider, useShellCrumbs } from '../page-chrome';
import { DrawerPageHeader } from './DrawerPageHeader';
import { SettingsPageTitleProvider } from './SettingsPageTitle';

function CrumbProbe(): ReactNode {
  return <div data-testid="crumbs">{useShellCrumbs().map((crumb) => crumb.label).join(' / ')}</div>;
}

describe('DrawerPageHeader', () => {
  it('names the page in the shell title row and draws no heading of its own there', () => {
    renderWithTheme(
      <PageChromeProvider>
        <DrawerPageHeader title="Profile" />
        <CrumbProbe />
      </PageChromeProvider>,
    );

    expect(screen.getByTestId('crumbs')).toHaveTextContent('Profile');
    expect(screen.queryByRole('heading')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Back' })).toBeNull();
  });

  it('names the menu entry, not its own title, on a page the Settings menu names', () => {
    renderWithTheme(
      <PageChromeProvider>
        <SettingsPageTitleProvider title="Webhooks">
          <DrawerPageHeader title="Inbound webhooks" />
        </SettingsPageTitleProvider>
        <CrumbProbe />
      </PageChromeProvider>,
    );

    expect(screen.getByTestId('crumbs')).toHaveTextContent(/^Webhooks$/);
  });

  it('keeps its own title where the menu names no page (a create form)', () => {
    renderWithTheme(
      <PageChromeProvider>
        <SettingsPageTitleProvider title="">
          <DrawerPageHeader title="Create token" />
        </SettingsPageTitleProvider>
        <CrumbProbe />
      </PageChromeProvider>,
    );

    expect(screen.getByTestId('crumbs')).toHaveTextContent(/^Create token$/);
  });

  it('draws the title as the page heading where no shell title row exists', () => {
    renderWithTheme(<DrawerPageHeader title="Profile" />);

    expect(screen.getByRole('heading', { level: 1, name: 'Profile' })).toBeInTheDocument();
  });

  it('offers a plain "Search" placeholder by default', () => {
    renderWithTheme(
      <DrawerPageHeader
        title="Secrets"
        showSearchInput
        slotProps={{ searchInput: { search: '', onChangeSearch: () => undefined } }}
      />,
    );

    expect(screen.getByPlaceholderText('Search')).toBeInTheDocument();
  });

  it('turns the add button off with addButton.disabled', () => {
    const onAdd = vi.fn();
    renderWithTheme(<DrawerPageHeader title="Tokens" showAddButton slotProps={{ addButton: { onAdd, disabled: true, tooltip: 'Add token' } }} />);
    const button = screen.getByRole('button', { name: 'Add token' });
    expect(button).toBeDisabled();
    fireEvent.click(button);
    expect(onAdd).not.toHaveBeenCalled();
  });
});
