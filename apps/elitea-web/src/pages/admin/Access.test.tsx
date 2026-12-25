/**
 * The Access page (ADR-0059 decision 6; R3.9b and R3.9c, issues 2615 and
 * 2616), mounted through the real admin router: the Administrators tab
 * assigns several roles and disables what the server says the caller may
 * not give, the Matrix tab is a holder's and shows a seeded role as locked,
 * the break-glass account is a holder of access.breakglass.manage's, and the
 * Posture tab mounts the posture list.
 */
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  getGetAccessPostureMockHandler,
  getGetAdministratorRoleSuggestionMockHandler,
  getGetAdministratorRoleSuggestionResponseMock,
  getListSealedCredentialsResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { confirmDangerousAction } from './__tests__/dangerousDialog';
import { mountAdmin, setActions, setUpAccess, tearDownAccess } from './__tests__/accessHarness';

const T = testTimeout(30_000);

/** The caller is user 11; Lee (21) holds the Security auditor role. */
const CALLER = '00000011-0000-4000-8001-000000000000';
const LEE = { user_id: '00000021-0000-4000-8001-000000000000', name: 'Lee Ops', email: 'lee@example.com', suspended: false };

let holderRoles: string[] = ['security_auditor'];

/** A built-in role as `GET /admin/access/roles` answers it, given by no group. */
function heldRole(name: string) {
  return { name, built_in: true, marker: 'declared', managed_by: [], also_direct: false };
}
let posted: unknown[] = [];

function serveHolders(): void {
  server.use(
    http.get('*/admin/access/roles', () =>
      HttpResponse.json({
        total: 2,
        rows: [
          {
            user_id: CALLER,
            name: 'Ada Admin',
            email: 'ada@example.com',
            suspended: false,
            roles: [heldRole('admin')],
          },
          { ...LEE, roles: holderRoles.map(heldRole) },
        ],
      }),
    ),
    http.post('*/admin/auth_users/administration', async ({ request }) => {
      const body = (await request.json()) as { role_names: string[] };
      posted.push(body);
      holderRoles = body.role_names;
      return HttpResponse.json({ ok: true });
    }),
  );
}

beforeEach(() => {
  setUpAccess();
  holderRoles = ['security_auditor'];
  posted = [];
  serveHolders();
});

afterEach(tearDownAccess);

async function openPicker(user: ReturnType<typeof userEvent.setup>, userId: string): Promise<void> {
  const cell = await screen.findByTestId(`admin-access-holder-roles-${userId}`);
  await user.click(within(cell).getByRole('combobox', { name: 'Administration roles' }));
}

describe('Access › Administrators', () => {
  it('assigns two roles to one person and shows both', async () => {
    const user = userEvent.setup();
    setActions(['access_read', 'access_review_export', 'users_manage'], CALLER);
    await mountAdmin('/access');

    await openPicker(user, LEE.user_id);
    await user.click(await screen.findByRole('option', { name: /^Platform administrator/ }));
    await user.click(screen.getByRole('option', { name: /^LLM manager/ }));
    await user.keyboard('{Escape}');
    await confirmDangerousAction(user, LEE.email);

    await waitFor(() => expect(posted).toHaveLength(1));
    expect(posted[0]).toMatchObject({
      action: 'set_admin_role',
      user_id: LEE.user_id,
      role_names: expect.arrayContaining(['admin', 'llm_manager', 'security_auditor']) as unknown,
    });
    const cell = screen.getByTestId(`admin-access-holder-roles-${LEE.user_id}`);
    await waitFor(() => expect(cell).toHaveTextContent('Platform administrator'));
    expect(cell).toHaveTextContent('LLM manager');
    expect(cell).toHaveTextContent('Security auditor');
  }, T);

  it('shows a role the caller may not give disabled, with the server reason', async () => {
    const user = userEvent.setup();
    setActions(['access_read', 'access_review_export', 'users_manage'], CALLER);
    await mountAdmin('/access');

    await openPicker(user, LEE.user_id);
    const superAdmin = await screen.findByTestId('admin-role-option-super_admin');
    expect(superAdmin).toHaveAttribute('aria-disabled', 'true');
    expect(superAdmin).toHaveTextContent('Only a global administrator assigns this role.');
    // The never-assigned role is listed, disabled, so its reason shows.
    expect(screen.getByTestId('admin-role-option-system')).toHaveAttribute('aria-disabled', 'true');
    // The empty built-in roles are not offered; an assignable role is enabled.
    expect(screen.queryByTestId('admin-role-option-editor')).toBeNull();
    expect(screen.queryByTestId('admin-role-option-viewer')).toBeNull();
    expect(screen.getByTestId('admin-role-option-llm_manager')).not.toHaveAttribute('aria-disabled');
  }, T);

  it('disables every role in the caller’s own row with the self-assignment reason', async () => {
    const user = userEvent.setup();
    setActions(['access_read', 'access_review_export', 'users_manage'], CALLER);
    await mountAdmin('/access');

    await openPicker(user, CALLER);
    const admin = await screen.findByTestId('admin-role-option-admin');
    expect(admin).toHaveAttribute('aria-disabled', 'true');
    expect(admin).toHaveTextContent('You cannot change your own administration roles.');
  }, T);

  it('shows the narrow role suggestion of an administrator, with no control to assign it', async () => {
    setActions(['access_read', 'access_review_export', 'users_manage', 'audit_trail_view'], CALLER);
    await mountAdmin('/access');

    // The v2.yaml example: 42 actions, covered by the LLM manager.
    const line = await screen.findByTestId(`admin-access-suggestion-${CALLER}`);
    expect(line).toHaveTextContent('Recent actions are covered by: LLM manager.');
    expect(line).toHaveTextContent('Based on 42 actions in the last 90 days.');
    expect(within(line).queryByRole('button')).toBeNull();
    // Only a holder of an administrator role has the line.
    expect(screen.queryByTestId(`admin-access-suggestion-${LEE.user_id}`)).toBeNull();
  }, T);

  it('says when the suggestion rests on the latest actions only, and names what it could not match', async () => {
    setActions(['access_read', 'access_review_export', 'audit_trail_view'], CALLER);
    server.use(
      getGetAdministratorRoleSuggestionMockHandler({
        ...getGetAdministratorRoleSuggestionResponseMock(),
        state: 'not_covered',
        roles: [],
        truncated: true,
        actions: 5000,
        oldest_action: '2026-11-20T08:00:00Z',
        outside: [{ method: 'PUT', route: '/api/v2/admin/identity_providers/administration/{key}', action: 'PUT', permissions: ['identity.sso.settings.manage'], count: 1 }],
        unknown: [{ method: 'POST', route: '/api/v2/admin/legacy_route', action: 'POST', permissions: [], count: 2 }],
      }),
    );
    await mountAdmin('/access');
    const line = await screen.findByTestId(`admin-access-suggestion-${CALLER}`);
    expect(line).toHaveTextContent('not covered by a narrow role');
    expect(line).toHaveTextContent('PUT /api/v2/admin/identity_providers/administration/{key}');
    expect(line).toHaveTextContent('Based on the latest 5000 actions only, since 2026-11-20.');
    expect(line).toHaveTextContent('Not matched to a permission: POST /api/v2/admin/legacy_route.');
  }, T);

  it('sends no suggestion request for a caller without the audit trail permission', async () => {
    let asked = 0;
    server.use(
      http.get('*/admin/access/roles/:userId/suggestion', () => {
        asked += 1;
        return HttpResponse.json({}, { status: 403 });
      }),
    );
    setActions(['access_read', 'access_review_export', 'users_manage'], CALLER);
    await mountAdmin('/access');
    await screen.findByTestId(`admin-access-holder-roles-${CALLER}`);
    expect(screen.queryByTestId(`admin-access-suggestion-${CALLER}`)).toBeNull();
    expect(asked).toBe(0);
  }, T);

  it('offers no change to a caller who cannot write users', async () => {
    setActions(['access_read', 'access_review_export'], CALLER);
    await mountAdmin('/access');
    const cell = await screen.findByTestId(`admin-access-holder-roles-${LEE.user_id}`);
    expect(within(cell).getByRole('combobox', { name: 'Administration roles' })).toHaveAttribute(
      'aria-disabled',
      'true',
    );
  }, T);
});

describe('Access › Matrix', () => {
  const MATRIX = {
    total: 1,
    rows: [{ name: 'models.alpha.view', admin: true, release_auditors: false }],
    roles: [
      { name: 'admin', built_in: true, marker: 'declared', display_name: 'Platform administrator' },
      { name: 'release_auditors', built_in: false, marker: null },
    ],
  };

  it('is shown to a holder of the matrix permission, with a seeded role locked', async () => {
    const user = userEvent.setup();
    setActions(['access_read', 'access_review_export', 'role_permissions_view', 'role_permissions_edit']);
    server.use(http.get('*/admin/permissions/administration/administration', () => HttpResponse.json(MATRIX)));
    await mountAdmin('/access');

    await user.click(await screen.findByTestId('admin-access-tab-matrix'));
    await vi.waitFor(() => expect(window.location.search).toBe('?tab=matrix'));
    expect(await screen.findByTestId('admin-roles-locked-admin')).toHaveTextContent('Locked');
    expect(screen.queryByTestId('admin-roles-locked-release_auditors')).toBeNull();
    await user.click(screen.getByRole('button', { name: 'Expand permission group: models.alpha' }));
    expect(screen.getByRole('checkbox', { name: 'admin: models.alpha.view' })).toBeDisabled();
    expect(screen.getByRole('checkbox', { name: 'release auditors: models.alpha.view' })).toBeEnabled();
  }, T);

  it('is not offered to a caller without the matrix permission', async () => {
    setActions(['access_read', 'access_review_export']);
    await mountAdmin('/access');
    await screen.findByTestId('admin-access-tab-administrators');
    expect(screen.queryByTestId('admin-access-tab-matrix')).toBeNull();
  }, T);
});

describe('Access › Break-glass link card', () => {
  // Break-glass has one home, Security > Break-glass (issue 4200): Access shows
  // a card that links there, never a second editor, and reads no sealed list.
  it('shows a holder of access.breakglass.manage a card that links to Security > Break-glass, and no tab', async () => {
    let reads = 0;
    server.use(
      http.get('*/admin/access/sealed_credentials', () => {
        reads += 1;
        return HttpResponse.json(getListSealedCredentialsResponseMock());
      }),
    );
    setActions(['access_read', 'access_review_export', 'break_glass_manage']);
    await mountAdmin('/access');
    const link = await screen.findByTestId('admin-access-break-glass-link');
    expect(link).toHaveAttribute('href', '/admin/app/security/break-glass');
    expect(screen.queryByTestId('admin-access-tab-break-glass')).toBeNull();
    expect(screen.queryByTestId('admin-access-break-glass-account')).toBeNull();
    expect(reads).toBe(0);
  }, T);

  it('shows no card without access.breakglass.manage', async () => {
    setActions(['access_read', 'access_review_export']);
    await mountAdmin('/access');
    await screen.findByTestId('admin-access-tab-administrators');
    expect(screen.queryByTestId('admin-access-break-glass-card')).toBeNull();
  }, T);

  it('opens the old tab address on the Break-glass page, for a holder', async () => {
    setActions(['access_read', 'access_review_export', 'break_glass_manage']);
    await mountAdmin('/access?tab=break-glass');
    await vi.waitFor(() => expect(window.location.pathname).toBe('/admin/app/security/break-glass'));
  }, T);

  it('falls back to the first tab at the old tab address for a caller without the permission', async () => {
    setActions(['access_read', 'access_review_export']);
    await mountAdmin('/access?tab=break-glass');
    await screen.findByTestId('admin-access-tab-administrators');
    expect(screen.getByTestId('admin-access-page')).toHaveAttribute('data-tab', 'administrators');
  }, T);
});

describe('Access › tab history and empty state', () => {
  it('adds a history entry per tab click, so Back returns to the previous tab', async () => {
    const user = userEvent.setup();
    setActions(['access_read', 'access_review_export']);
    await mountAdmin('/access');
    await user.click(await screen.findByTestId('admin-access-tab-roles'));
    await vi.waitFor(() => expect(window.location.search).toBe('?tab=roles'));
    window.history.back();
    await vi.waitFor(() => expect(screen.getByTestId('admin-access-page')).toHaveAttribute('data-tab', 'administrators'));
  }, T);

  it('shows no tab and no matrix to a caller whose roles open none of the views', async () => {
    setActions([]);
    await mountAdmin('/access');
    expect(await screen.findByTestId('admin-access-no-tab')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-access-tabs')).toBeNull();
    expect(screen.queryByTestId('admin-roles-matrix')).toBeNull();
  }, T);
});

describe('Access › Posture', () => {
  it('mounts the posture list for a holder of access.roles.view', async () => {
    setActions(['access_read', 'access_review_export']);
    server.use(getGetAccessPostureMockHandler());
    await mountAdmin('/access?tab=posture');
    expect(await screen.findByTestId('admin-access-posture-list')).toBeInTheDocument();
  }, T);
});
