/**
 * Access › Administrators: a role a SCIM group gives (ADR-0059 R4.4b, issue
 * 2622). The row names the group and the binding, the role cannot be removed
 * here, an unrelated change sends the role back unchanged (it stays managed),
 * and "Grant directly" sends it in `direct_role_names` after the critical
 * dialog.
 */
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { confirmDangerousAction } from './__tests__/dangerousDialog';
import { mountAdmin, setActions, setUpAccess, tearDownAccess } from './__tests__/accessHarness';

const T = testTimeout(30_000);

const CALLER = '00000011-0000-4000-8001-000000000000';
const KIM = { user_id: '00000031-0000-4000-8001-000000000000', name: 'Kim Models', email: 'kim@example.com', suspended: false };
const BINDING = { id: '00000007-0000-4000-8001-000000000000', display_name: 'LLM Managers' };

let alsoDirect = false;
let posted: Record<string, unknown>[] = [];

function serveHolders(): void {
  server.use(
    http.get('*/admin/access/roles', () =>
      HttpResponse.json({
        total: 1,
        rows: [
          {
            ...KIM,
            roles: [
              { name: 'llm_manager', built_in: true, marker: 'declared', managed_by: [BINDING], also_direct: alsoDirect },
              { name: 'security_auditor', built_in: true, marker: 'declared', managed_by: [], also_direct: false },
            ],
          },
        ],
      }),
    ),
    http.post('*/admin/auth_users/administration', async ({ request }) => {
      posted.push((await request.json()) as Record<string, unknown>);
      return HttpResponse.json({ ok: true });
    }),
  );
}

beforeEach(() => {
  setUpAccess();
  alsoDirect = false;
  posted = [];
  serveHolders();
});

afterEach(tearDownAccess);

describe('Access › Administrators › managed by a group', () => {
  it('names the group and the binding, and offers no removal of the role', async () => {
    const user = userEvent.setup();
    setActions(['access_read', 'access_review_export', 'users_manage'], CALLER);
    await mountAdmin('/access');

    const line = await screen.findByTestId(`admin-access-managed-${KIM.user_id}-llm_manager`);
    expect(line).toHaveTextContent('LLM manager: managed by the group “LLM Managers” (binding 00000007…).');
    const cell = screen.getByTestId(`admin-access-holder-roles-${KIM.user_id}`);
    await user.click(within(cell).getByRole('combobox', { name: 'Administration roles' }));
    const option = await screen.findByTestId('admin-role-option-llm_manager');
    expect(option).toHaveAttribute('aria-disabled', 'true');
    expect(option).toHaveTextContent('Given by the identity provider group “LLM Managers” (binding 00000007…).');
    // A role no group gives stays removable.
    expect(screen.getByTestId('admin-role-option-security_auditor')).not.toHaveAttribute('aria-disabled');
  }, T);

  it('keeps the group role managed on an unrelated change', async () => {
    const user = userEvent.setup();
    setActions(['access_read', 'access_review_export', 'users_manage'], CALLER);
    await mountAdmin('/access');

    const cell = await screen.findByTestId(`admin-access-holder-roles-${KIM.user_id}`);
    await user.click(within(cell).getByRole('combobox', { name: 'Administration roles' }));
    await user.click(await screen.findByRole('option', { name: /^Security auditor/ }));
    await user.keyboard('{Escape}');
    await confirmDangerousAction(user, KIM.email);

    await waitFor(() => expect(posted).toHaveLength(1));
    expect(posted[0]).toMatchObject({ action: 'set_admin_role', user_id: KIM.user_id, role_names: ['llm_manager'] });
    expect(posted[0]).not.toHaveProperty('direct_role_names');
  }, T);

  it('grants the group role directly through the critical dialog', async () => {
    const user = userEvent.setup();
    setActions(['access_read', 'access_review_export', 'users_manage'], CALLER);
    await mountAdmin('/access');

    await user.click(await screen.findByTestId(`admin-access-grant-directly-${KIM.user_id}-llm_manager`));
    const dialog = await screen.findByTestId('admin-dangerous-dialog');
    expect(dialog).toHaveTextContent('Grant a group role directly');
    await confirmDangerousAction(user, KIM.email);

    await waitFor(() => expect(posted).toHaveLength(1));
    expect(posted[0]).toMatchObject({
      action: 'set_admin_role',
      user_id: KIM.user_id,
      role_names: ['llm_manager', 'security_auditor'],
      direct_role_names: ['llm_manager'],
      reason_code: 'incident',
    });
  }, T);

  it('says when the role is also granted directly, and offers no second grant', async () => {
    alsoDirect = true;
    setActions(['access_read', 'access_review_export', 'users_manage'], CALLER);
    await mountAdmin('/access');
    const line = await screen.findByTestId(`admin-access-managed-${KIM.user_id}-llm_manager`);
    expect(line).toHaveTextContent('Also granted directly');
    expect(screen.queryByTestId(`admin-access-grant-directly-${KIM.user_id}-llm_manager`)).toBeNull();
  }, T);

  it('disables the direct grant for a caller who cannot write users', async () => {
    setActions(['access_read', 'access_review_export'], CALLER);
    await mountAdmin('/access');
    expect(await screen.findByTestId(`admin-access-grant-directly-${KIM.user_id}-llm_manager`)).toBeDisabled();
  }, T);
});
