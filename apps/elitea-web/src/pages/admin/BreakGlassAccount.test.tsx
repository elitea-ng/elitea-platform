/**
 * Security > Break-glass > the reserved account, the sealed credentials and
 * the policy (issue 4200): what Access and Configuration link to. The page
 * is the one home; it shows these to a stated holder of `access.breakglass.manage`
 * only, because every read of the sealed list is a security audit event.
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import { HttpResponse, http } from 'msw';

import {
  getListSealedCredentialsMockHandler,
  getListSealedCredentialsResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { mountAdmin, setActions, setUpAccess, tearDownAccess } from './__tests__/accessHarness';

const T = testTimeout(30_000);

const POLICY_SECTION = {
  id: 'break_glass',
  title: 'Break-glass',
  description: 'Durations, caps and the approval switch.',
  fields: [{ key: 'break_glass_approval_required', type: 'boolean', title: 'Approval Required', section: 'break_glass', default: true }],
};

beforeEach(() => {
  setUpAccess();
  server.use(
    http.get('*/admin/plugin_config_schemas/administration', () => HttpResponse.json({ sections: [POLICY_SECTION] })),
    http.get('*/admin/plugin_config_values/administration/:section', () =>
      HttpResponse.json({ values: { break_glass_approval_required: true } }),
    ),
  );
});
afterEach(tearDownAccess);

describe('Break-glass › account, sealed credentials and policy', () => {
  it('shows the reserved account and the sealed credentials to a holder of access.breakglass.manage, no secret', async () => {
    setActions(['access_read', 'break_glass_manage', 'break_glass_review']);
    server.use(getListSealedCredentialsMockHandler());
    await mountAdmin('/security/break-glass');

    const account = await screen.findByTestId('admin-access-break-glass-account');
    expect(account).toHaveTextContent('break-glass@centry.user');
    for (const row of getListSealedCredentialsResponseMock().rows) {
      expect(screen.getByTestId(`admin-access-sealed-${row.id}`)).toBeInTheDocument();
    }
    // Metadata only: nothing that looks like a credential is on the page.
    expect(screen.getByTestId('break-glass-account').textContent).not.toMatch(/bg_|selector|verifier|digest/i);
  }, T);

  it('says the account does not exist yet when no credential is unbound', async () => {
    setActions(['access_read', 'break_glass_manage']);
    const bound = getListSealedCredentialsResponseMock().rows.filter((row) => !row.unbound);
    server.use(http.get('*/admin/access/sealed_credentials', () => HttpResponse.json({ total: bound.length, rows: bound })));
    await mountAdmin('/security/break-glass');
    expect(await screen.findByTestId('admin-access-break-glass-no-account')).toBeInTheDocument();
  }, T);

  it('hosts the one editor of the break-glass policy section, for the holder', async () => {
    setActions(['access_read', 'break_glass_manage']);
    server.use(getListSealedCredentialsMockHandler());
    await mountAdmin('/security/break-glass');
    const policy = await screen.findByTestId('break-glass-policy');
    await waitFor(() => expect(policy).toHaveTextContent('Approval Required'));
    expect(screen.getByRole('switch', { name: /Approval Required/ })).toBeInTheDocument();
  }, T);

  it('reads the list once on opening: not again on focus or a refetch', async () => {
    let reads = 0;
    server.use(
      http.get('*/admin/access/sealed_credentials', () => {
        reads += 1;
        return HttpResponse.json(getListSealedCredentialsResponseMock());
      }),
    );
    setActions(['access_read', 'break_glass_manage']);
    await mountAdmin('/security/break-glass', 5 * 60_000);
    await screen.findByTestId('admin-access-break-glass-account');
    window.dispatchEvent(new Event('focus'));
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(() => expect(reads).toBe(1));
  }, T);

  it('shows nothing of it, and never reads the sealed list, without access.breakglass.manage', async () => {
    let reads = 0;
    server.use(
      http.get('*/admin/access/sealed_credentials', () => {
        reads += 1;
        return HttpResponse.json({ total: 0, rows: [] });
      }),
    );
    setActions(['access_read', 'break_glass_review']);
    await mountAdmin('/security/break-glass');
    await screen.findByTestId('admin-nav');
    expect(screen.queryByTestId('break-glass-account')).toBeNull();
    expect(screen.queryByTestId('break-glass-policy')).toBeNull();
    expect(reads).toBe(0);
  }, T);
});

describe('Access › item labels of merged pages', () => {
  it('names the tab a role opens, never the raw id', async () => {
    const { consoleItemLabel } = await import('./accessCopy');
    expect(consoleItemLabel('permission-trimming')).toBe('Permission trimming');
    expect(consoleItemLabel('access-history')).toBe('Access history');
    expect(consoleItemLabel('credential-inventory')).toBe('Credential inventory');
    expect(consoleItemLabel('audit-trail')).toBe('Audit Trail');
  });
});
