/**
 * Access › Tokens (ADR-0059 decision 7; R1.3a and R3.9c, issues 2507 and
 * 2616): the tokens with administration access, `scoped` and `inherit`,
 * from the contract example, with owner, scopes and last use, and never a
 * token value.
 */
import { screen, within } from '@testing-library/react';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import {
  getListAdministrationAccessTokensMockHandler,
  getListAdministrationAccessTokensResponseMock,
} from '@/shared/api/generated/admin/admin.msw';
import { server } from '@/test/setup';
import { testTimeout } from '@/test/timeouts';

import { mountAdmin, setUpAccess, tearDownAccess } from './__tests__/accessHarness';

const T = testTimeout(30_000);

beforeEach(setUpAccess);
afterEach(tearDownAccess);

describe('Access › Tokens', () => {
  it('lists the scoped and the inherit tokens with owner, scopes and last use, and no token value', async () => {
    server.use(getListAdministrationAccessTokensMockHandler());
    await mountAdmin('/access?tab=tokens');

    const example = getListAdministrationAccessTokensResponseMock();
    const kinds = new Set<string>();
    for (const token of example.rows) {
      const row = await screen.findByTestId(`admin-access-token-${token.id}`);
      kinds.add(row.getAttribute('data-access') ?? '');
      expect(row).toHaveTextContent(token.owner_email);
      for (const scope of token.admin_scopes) expect(within(row).getByText(scope)).toBeInTheDocument();
      const used = screen.getByTestId(`admin-access-token-used-${token.id}`);
      if (token.last_used_at === null) expect(used).toHaveTextContent('Not seen');
      else expect(used).not.toHaveTextContent('Not seen');
    }
    expect([...kinds].sort()).toEqual(['inherit', 'scoped']);
    // No token value: the page carries nothing shaped like one.
    expect(screen.getByTestId('admin-access-page').textContent).not.toMatch(/elitea_pat|token_value|\b[0-9a-f]{8}-[0-9a-f]{4}-/i);
  }, T);

  it('shows the end date of an inherit token only when the server sends one', async () => {
    const example = getListAdministrationAccessTokensResponseMock();
    const rows = example.rows.map((row) =>
      row.admin_access === 'inherit' ? { ...row, inherit_ends_on: '2027-03-01' } : row,
    );
    server.use(http.get('*/admin/access/tokens', () => HttpResponse.json({ ...example, rows })));
    await mountAdmin('/access?tab=tokens');

    const inherit = rows.find((row) => row.admin_access === 'inherit');
    expect(await screen.findByTestId(`admin-access-token-ends-${inherit?.id ?? 0}`)).toHaveTextContent('Ends on');
  }, T);

  it('shows no end date while the sunset date is not set', async () => {
    server.use(getListAdministrationAccessTokensMockHandler());
    await mountAdmin('/access?tab=tokens');
    await screen.findByTestId('admin-access-token-31');
    expect(screen.queryByTestId('admin-access-token-ends-31')).toBeNull();
  }, T);
});
