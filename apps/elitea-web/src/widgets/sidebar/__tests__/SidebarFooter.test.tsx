/**
 * SidebarFooter.test.tsx — the rail's foot: the account menu (Settings,
 * Credentials, Help Center, as on the desktop) and the support
 * assistant bar. The menu itself is covered in `widgets/account-menu`.
 */
import userEvent from '@testing-library/user-event';
import { screen, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';

import { server } from '../../../test/setup';
import { renderAtPath } from './testRouter';
import { SidebarAccount, SidebarFooterBar } from '../ui/SidebarFooter';

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('*/social/author', () => HttpResponse.json({ id: '00000003-0000-4000-8001-000000000000', name: 'Alex K', email: 'alex@example.com' })),
    http.get('*/auth/permissions/administration', () => HttpResponse.json([])),
    http.get('*/.well-known/elitea-client', () => HttpResponse.json({ server_version: '1.72' })),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

describe('SidebarAccount — the account menu at the rail\'s foot', () => {
  it('holds Settings, Credentials and Help Center', async () => {
    const user = userEvent.setup();
    await renderAtPath('/chat', <SidebarAccount collapsed={false} credentials />);
    await user.click(screen.getByTestId('shell-account'));
    const menu = await screen.findByRole('menu', { name: 'Account menu' });
    for (const name of ['Settings', 'Credentials', 'Get help', 'Sign out']) {
      expect(within(menu).getByRole('menuitem', { name })).toBeInTheDocument();
    }
    expect(screen.getByTestId('account-menu-version')).toHaveTextContent('Version dev');
  });

  it('leaves Credentials out for a person who may not open them', async () => {
    const user = userEvent.setup();
    await renderAtPath('/chat', <SidebarAccount collapsed={false} />);
    await user.click(screen.getByTestId('shell-account'));
    const menu = await screen.findByRole('menu', { name: 'Account menu' });
    expect(within(menu).getByRole('menuitem', { name: 'Get help' })).toBeInTheDocument();
    expect(within(menu).queryByRole('menuitem', { name: 'Credentials' })).not.toBeInTheDocument();
    expect(within(menu).queryByRole('menuitem', { name: 'Catalog' })).not.toBeInTheDocument();
  });

  it('spaces the row on the spacing scale, closer to the edge in the collapsed rail', async () => {
    for (const [collapsed, inline] of [[false, 1], [true, 0.5]] as const) {
      const { container, unmount } = await renderAtPath('/chat', <SidebarAccount collapsed={collapsed} />);
      expect(rulesOf(container.firstElementChild as HTMLElement)).toContain(`padding-block: ${spacingStep(0.5)}; padding-inline: ${spacingStep(inline)};`);
      unmount();
    }
  });
});

/**
 * The 3.25rem "Support Bot | ?" bar under the account menu
 * (`SidebarBody.jsx`'s `styles.footerBlock`), there only when the deployment
 * has a support assistant.
 */
describe('SidebarFooterBar — the support assistant bar', () => {
  it('renders the Support Bot hit area and the help icon when an assistant handle is supplied', async () => {
    await renderAtPath(
      '/chat',
      <SidebarFooterBar
        collapsed={false}
        onToggleAssistant={() => undefined}
      />,
    );
    expect(screen.getByTestId('sidebar-support-assistant')).toBeInTheDocument();
    expect(screen.getByText('Support Bot')).toBeInTheDocument();
    // The "?" is an icon button here, not the full-width labelled row.
    expect(screen.queryByText('Help Center')).not.toBeInTheDocument();
    expect(screen.getByLabelText('Help Center')).toHaveAttribute('href', '/help-center');
  });

  it('keeps the label clear of the floating launcher by three steps', async () => {
    await renderAtPath('/chat', <SidebarFooterBar collapsed={false} onToggleAssistant={() => undefined} />);
    expect(getComputedStyle(screen.getByText('Support Bot')).marginLeft).toBe(spacingStep(3));
  });

  it('invokes the assistant handle when the Support Bot area is clicked', async () => {
    const user = userEvent.setup();
    let opened = 0;
    await renderAtPath(
      '/chat',
      <SidebarFooterBar
        collapsed={false}
        onToggleAssistant={() => {
          opened += 1;
        }}
      />,
    );
    await user.click(screen.getByTestId('sidebar-support-assistant'));
    expect(opened).toBe(1);
  });

  it('renders nothing without an assistant: Help Center is in the account menu', async () => {
    for (const collapsed of [false, true]) {
      const { container, unmount } = await renderAtPath('/chat', <SidebarFooterBar collapsed={collapsed} />);
      expect(screen.queryByTestId('sidebar-support-assistant')).not.toBeInTheDocument();
      expect(container.querySelector('a[href="/help-center"]')).toBeNull();
      unmount();
    }
  });
});
