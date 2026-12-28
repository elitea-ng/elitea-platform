/**
 * Access › Roles and Compare (ADR-0059 decision 6 and decision 8; R3.9c,
 * issue 2616): a role shown as the console items it opens, with read or
 * write and its seed status, from the contract example; and two roles side
 * by side from the comparison route's example.
 */
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import {
  getCompareAccessRoleDefinitionsResponseMock,
  getGetAccessRoleDefinitionsMockHandler,
  getGetAccessRoleDefinitionsResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { mountAdmin, setUpAccess, tearDownAccess } from './__tests__/accessHarness';

const T = testTimeout(30_000);

beforeEach(setUpAccess);
afterEach(tearDownAccess);

describe('Access › Roles', () => {
  it('renders each role of the contract example as areas, with its level and seed status', async () => {
    server.use(getGetAccessRoleDefinitionsMockHandler());
    await mountAdmin('/access?tab=roles');

    const example = getGetAccessRoleDefinitionsResponseMock();
    for (const role of example.roles) {
      const row = await screen.findByTestId(`admin-access-role-${role.name}`);
      for (const area of role.areas) {
        for (const entry of area.items) {
          expect(within(row).getByTestId(`admin-access-item-${role.name}-${entry.id}`)).toHaveAttribute(
            'data-level',
            entry.level,
          );
        }
      }
      expect(screen.getByTestId(`admin-access-status-${role.name}`)).toHaveAttribute('data-status', role.status);
    }
    // A built-in role is locked; a custom role is not.
    expect(screen.getByTestId('admin-access-locked-admin')).toHaveTextContent('Locked');
    expect(screen.queryByTestId('admin-access-locked-release_auditors')).toBeNull();
    expect(screen.getByTestId('admin-access-item-release_auditors-audit-trail')).toHaveTextContent('view');
    expect(screen.getByTestId('admin-access-item-admin-users')).toHaveTextContent('change');
    // Who may assign it is the server's answer.
    expect(screen.getByTestId('admin-access-assignable-super_admin')).toHaveTextContent(
      'Only a global administrator assigns this role.',
    );
  }, T);

  it('tells a matrix-only holder the definitions are not theirs to read', async () => {
    server.use(
      http.get('*/console/access/role-definitions', () => HttpResponse.json({ error: 'forbidden' }, { status: 403 })),
    );
    await mountAdmin('/access?tab=roles');
    expect(await screen.findByTestId('admin-access-definitions-refused')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-access-definitions-error')).toBeNull();
  }, T);

  it('says so when the role definitions cannot be read', async () => {
    server.use(
      http.get('*/console/access/role-definitions', () => HttpResponse.json({ error: 'down' }, { status: 503 })),
    );
    await mountAdmin('/access?tab=roles');
    expect(await screen.findByTestId('admin-access-definitions-error')).toBeInTheDocument();
  }, T);
});

describe('Access › Compare', () => {
  it('shows two roles side by side, by console page and by permission', async () => {
    const user = userEvent.setup();
    const example = getCompareAccessRoleDefinitionsResponseMock();
    let asked = '';
    server.use(
      http.get('*/console/access/role-definitions/compare', ({ request }) => {
        asked = new URL(request.url).search;
        return HttpResponse.json(example);
      }),
    );
    await mountAdmin('/access?tab=compare');

    await user.click(within(await screen.findByTestId('admin-access-compare-a')).getByRole('combobox'));
    await user.click(await screen.findByRole('option', { name: 'Platform administrator' }));
    expect(screen.getByTestId('admin-access-compare-pick')).toBeInTheDocument();
    await user.click(within(screen.getByTestId('admin-access-compare-b')).getByRole('combobox'));
    await user.click(await screen.findByRole('option', { name: 'LLM manager' }));

    await screen.findByTestId('admin-access-comparison');
    expect(asked).toBe('?a=admin&b=llm_manager');
    for (const entry of example.items) {
      const row = screen.getByTestId(`admin-access-compare-item-${entry.id}`);
      const [, levelA, levelB] = within(row).getAllByRole('cell');
      expect(levelA?.querySelector('[data-level]')).toHaveAttribute('data-level', entry.level_a);
      expect(levelB?.querySelector('[data-level]')).toHaveAttribute('data-level', entry.level_b);
    }
    expect(screen.getByTestId('admin-access-compare-both')).toHaveTextContent(example.permissions.both.join(', '));
    expect(screen.getByTestId('admin-access-compare-only-a')).toHaveTextContent(example.permissions.only_a.join(', '));
    expect(screen.getByTestId('admin-access-compare-only-b')).toHaveTextContent('None');
  }, T);
});
