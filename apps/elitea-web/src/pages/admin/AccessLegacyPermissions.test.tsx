/**
 * The custom roles with a legacy permission on the Access page (ADR-0059
 * R4.5, issue 2551) against MSW: the list from the contract example (a
 * custom role with runtime.plugins and its proposed set), the replacement
 * that sends the dialog's reason, the refusal and the list read again after
 * it, and the posture check that
 * shows the same list while it needs attention.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { HttpResponse, http } from 'msw';
import type { ReactNode } from 'react';

import {
  getListLegacyPermissionRolesMockHandler,
  getListLegacyPermissionRolesResponseMock,
  getReplaceLegacyPermissionsMockHandler,
} from '@/shared/api/generated/admin/admin.msw';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import type { AccessPostureCheck } from '@/shared/api/generated/model';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';

import { AccessLegacyPermissions } from './AccessLegacyPermissions';
import { AdminAccessPostureCheck } from './AdminAccessPostureCheck';

function renderWithClient(node: ReactNode): void {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  renderWithTheme(<QueryClientProvider client={queryClient}>{node}</QueryClientProvider>);
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
});

afterEach(() => {
  resetGeneratedClient();
});

async function confirmReplacement(role: string): Promise<void> {
  const user = userEvent.setup();
  await user.click(await screen.findByTestId(`admin-access-legacy-replace-${role}`));
  await user.selectOptions(await screen.findByTestId('admin-dangerous-reason-code'), 'correction');
  await user.type(screen.getByTestId('admin-dangerous-target'), role);
  await user.click(screen.getByTestId('admin-dangerous-confirm'));
}

describe('AccessLegacyPermissions', () => {
  it('shows a custom role with runtime.plugins and the proposed set', async () => {
    server.use(getListLegacyPermissionRolesMockHandler());
    renderWithClient(<AccessLegacyPermissions />);

    const example = getListLegacyPermissionRolesResponseMock().roles[0];
    expect(example?.legacy).toEqual(['runtime.plugins']);
    const role = await screen.findByTestId('admin-access-legacy-role-plugin_operator');
    expect(within(role).getByTestId('admin-access-legacy-held-plugin_operator')).toHaveTextContent('runtime.plugins');
    const proposed = within(role).getByTestId('admin-access-legacy-proposed-plugin_operator');
    for (const name of example?.proposed ?? []) {
      expect(proposed).toHaveTextContent(name);
    }
    expect(proposed).not.toHaveTextContent('runtime.plugins');
  });

  it('replaces with the reason of the dangerous-action dialog', async () => {
    let seen: { path: string; code: string | null } | undefined;
    server.use(
      getListLegacyPermissionRolesMockHandler(),
      getReplaceLegacyPermissionsMockHandler((info) => {
        seen = { path: new URL(info.request.url).pathname, code: info.request.headers.get('Elitea-Reason-Code') };
        return { role: 'plugin_operator', removed: ['runtime.plugins'], added: [], proposed: [] };
      }),
    );
    renderWithClient(<AccessLegacyPermissions />);
    await confirmReplacement('plugin_operator');

    await expect.poll(() => seen).toEqual({
      path: '/api/v2/console/access/legacy_permissions/plugin_operator/replace',
      code: 'correction',
    });
    expect(screen.queryByTestId('admin-access-legacy-replace-error')).not.toBeInTheDocument();
  });

  it('says why a refused replacement did not happen', async () => {
    server.use(
      getListLegacyPermissionRolesMockHandler(),
      http.post('*/console/access/legacy_permissions/:role/replace', () =>
        HttpResponse.json(
          { error: 'you can grant or revoke only permissions that you hold', code: 'role_permission_not_held' },
          { status: 403 },
        ),
      ),
    );
    renderWithClient(<AccessLegacyPermissions />);
    await confirmReplacement('plugin_operator');

    expect(await screen.findByTestId('admin-access-legacy-replace-error')).toHaveTextContent(
      'you must hold every permission it removes or adds',
    );
  });

  it('reads the list again after a refused replacement, so a stale role is not retried', async () => {
    let reads = 0;
    server.use(
      getListLegacyPermissionRolesMockHandler(() => {
        reads += 1;
        return reads === 1 ? getListLegacyPermissionRolesResponseMock() : { roles: [] };
      }),
      http.post('*/console/access/legacy_permissions/:role/replace', () =>
        HttpResponse.json({ error: 'the role changed; read the list again' }, { status: 409 }),
      ),
    );
    renderWithClient(<AccessLegacyPermissions />);
    await confirmReplacement('plugin_operator');

    await expect.poll(() => reads).toBe(2);
    await expect.poll(() => screen.queryByTestId('admin-access-legacy-role-plugin_operator')).toBeNull();
  });

  it('shows nothing when no custom role holds a legacy permission', async () => {
    server.use(getListLegacyPermissionRolesMockHandler({ roles: [] }));
    renderWithClient(<AccessLegacyPermissions />);
    await expect.poll(() => screen.queryByTestId('admin-access-legacy-error')).toBeNull();
    expect(screen.queryByTestId('admin-access-legacy')).not.toBeInTheDocument();
  });

  it('is listed under the posture check while the check needs attention', async () => {
    server.use(getListLegacyPermissionRolesMockHandler());
    const check: AccessPostureCheck = {
      id: 'custom_role_legacy_permission',
      severity: 'warn',
      state: 'attention',
      text_key: 'admin.access.posture.custom_role_legacy_permission',
      text: 'These custom roles hold a legacy permission: plugin_operator.',
      facts: { count: 1, roles: ['plugin_operator'], people: [], credentials: [], elevations: [] },
    };
    renderWithClient(
      <ul>
        <AdminAccessPostureCheck check={check} />
      </ul>,
    );
    const row = screen.getByTestId('admin-access-posture-check-custom_role_legacy_permission');
    expect(await within(row).findByTestId('admin-access-legacy-proposed-plugin_operator')).toBeInTheDocument();
  });
});
