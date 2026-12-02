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
  getGetAdminConsoleDocumentResponseMock,
  getGetAdministratorRoleSuggestionMockHandler,
  getGetAdministratorRoleSuggestionResponseMock,
  getListSealedCredentialsMockHandler,
  getListSealedCredentialsResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { confirmDangerousAction } from './__tests__/dangerousDialog';
import { mountAdmin, setActions, setUpAccess, tearDownAccess } from './__tests__/accessHarness';

const T = testTimeout(30_000);

/** The caller is user 11; Lee (21) holds the Security auditor role. */
const CALLER = 11;
const LEE = { user_id: 21, name: 'Lee Ops', email: 'lee@example.com', suspended: false };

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

async function openPicker(user: ReturnType<typeof userEvent.setup>, userId: number): Promise<void> {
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

describe('Access › Break-glass account', () => {
  it('shows the reserved account and the sealed credentials to a holder of access.breakglass.manage, no secret', async () => {
    setActions(['access_read', 'access_review_export', 'break_glass_manage']);
    server.use(getListSealedCredentialsMockHandler());
    await mountAdmin('/access?tab=break-glass');

    const account = await screen.findByTestId('admin-access-break-glass-account');
    expect(account).toHaveTextContent('break-glass@centry.user');
    const example = getListSealedCredentialsResponseMock();
    for (const row of example.rows) {
      expect(screen.getByTestId(`admin-access-sealed-${row.id}`)).toBeInTheDocument();
    }
    // Metadata only: nothing that looks like a credential is on the page.
    expect(screen.getByTestId('admin-access-page').textContent).not.toMatch(/bg_|selector|verifier|digest/i);
    expect(screen.queryByTestId('admin-access-break-glass-hidden')).toBeNull();
  }, T);

  // A deep link waits for the document: no other tab is chosen or read first.
  it('opens a deep link to the tab once the document answers, choosing no other tab before', async () => {
    setActions(['break_glass_manage']);
    let answer: () => void = () => undefined;
    const answered = new Promise<void>((resolve) => {
      answer = resolve;
    });
    const reads: string[] = [];
    server.events.on('request:start', ({ request }) => {
      const path = new URL(request.url).pathname;
      if (path.includes('/admin/access/') && !path.endsWith('/sealed_credentials')) reads.push(path);
    });
    server.use(
      getListSealedCredentialsMockHandler(),
      http.get('*/admin/console', async () => {
        await answered;
        return HttpResponse.json({ ...getGetAdminConsoleDocumentResponseMock(), actions: ['break_glass_manage'] });
      }),
    );
    await mountAdmin('/access?tab=break-glass', 0, 'admin-access-loading');
    expect(screen.queryByTestId('admin-access-break-glass-hidden')).toBeNull();
    expect(screen.queryByTestId('admin-access-tab-administrators')).toBeNull();
    answer();
    expect(await screen.findByTestId('admin-access-break-glass-account')).toBeInTheDocument();
    expect(reads).toEqual([]);
    server.events.removeAllListeners();
  }, T);

  it('says the account does not exist yet when no credential is unbound', async () => {
    setActions(['access_read', 'access_review_export', 'break_glass_manage']);
    const bound = getListSealedCredentialsResponseMock().rows.filter((row) => !row.unbound);
    server.use(http.get('*/admin/access/sealed_credentials', () => HttpResponse.json({ total: bound.length, rows: bound })));
    await mountAdmin('/access?tab=break-glass');
    expect(await screen.findByTestId('admin-access-break-glass-no-account')).toBeInTheDocument();
  }, T);

  it('reads the list once per opening of the tab: not again on focus, again on a later opening', async () => {
    const user = userEvent.setup();
    let reads = 0;
    server.use(
      http.get('*/admin/access/sealed_credentials', () => {
        reads += 1;
        return HttpResponse.json(getListSealedCredentialsResponseMock());
      }),
    );
    setActions(['access_read', 'access_review_export', 'break_glass_manage']);
    // A client that keeps queries cached: the tab itself must drop its copy.
    await mountAdmin('/access?tab=break-glass', 5 * 60_000);
    await screen.findByTestId('admin-access-break-glass-account');
    window.dispatchEvent(new Event('focus'));
    document.dispatchEvent(new Event('visibilitychange'));
    await user.click(screen.getByTestId('admin-access-tab-roles'));
    await user.click(screen.getByTestId('admin-access-tab-break-glass'));
    await screen.findByTestId('admin-access-break-glass-account');
    expect(reads).toBe(2);
  }, T);

  it('is not offered, and never read, without access.breakglass.manage; the page says who sees it', async () => {
    let reads = 0;
    server.use(
      http.get('*/admin/access/sealed_credentials', () => {
        reads += 1;
        return HttpResponse.json({ total: 0, rows: [] });
      }),
    );
    setActions(['access_read', 'access_review_export']);
    await mountAdmin('/access?tab=break-glass');
    expect(await screen.findByTestId('admin-access-break-glass-hidden')).toHaveTextContent('access.breakglass.manage');
    expect(screen.queryByTestId('admin-access-tab-break-glass')).toBeNull();
    // The unknown tab falls back to the first one shown.
    expect(screen.getByTestId('admin-access-page')).toHaveAttribute('data-tab', 'administrators');
    expect(reads).toBe(0);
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
