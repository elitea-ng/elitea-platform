/**
 * Access › Tokens (ADR-0059 decision 7; R1.3a and R3.9c, issues 2507 and
 * 2616; R4.2, issue 2548): the tokens with administration access, from the
 * contract example, with owner, scopes and last use, and never a token
 * value. The contract no longer has an `inherit` row; a row a stale server
 * still sends is shown as None, with no scopes and no end date.
 */
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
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
  it('lists the tokens with owner, scopes and last use, and no token value', async () => {
    server.use(getListAdministrationAccessTokensMockHandler());
    await mountAdmin('/access?tab=tokens');

    const example = getListAdministrationAccessTokensResponseMock();
    const kinds = new Set<string>();
    for (const token of example.rows) {
      const row = await screen.findByTestId(`admin-access-token-${token.id}`);
      kinds.add(row.getAttribute('data-access') ?? '');
      expect(row).toHaveTextContent(token.owner_email);
      for (const scope of token.admin_scopes) {
        if (token.admin_access === 'scoped') expect(within(row).getByText(scope)).toBeInTheDocument();
        else expect(within(row).queryByText(scope)).not.toBeInTheDocument();
      }
      const used = screen.getByTestId(`admin-access-token-used-${token.id}`);
      if (token.last_used_at === null) expect(used).toHaveTextContent('Not seen');
      else expect(used).not.toHaveTextContent('Not seen');
    }
    expect([...kinds].sort()).toEqual(['scoped']);
    // No token value: the page carries nothing shaped like one.
    expect(screen.getByTestId('admin-access-page').textContent).not.toMatch(/elitea_pat|token_value|\b[0-9a-f]{8}-[0-9a-f]{4}-/i);
  }, T);

  it('shows an inherit token a stale server sends as None, with no end date', async () => {
    const example = getListAdministrationAccessTokensResponseMock();
    // The contract has no `inherit` row since 2026-12-20: a stale server is simulated by hand.
    const stale = { ...example.rows[0]!, id: '00009001-0000-4000-8001-000000000000', admin_access: 'inherit', admin_scopes: [] };
    const rows = [stale, ...example.rows];
    server.use(http.get('*/console/access/tokens', () => HttpResponse.json({ ...example, rows })));
    await mountAdmin('/access?tab=tokens');

    const row = await screen.findByTestId(`admin-access-token-${stale.id}`);
    expect(within(row).getByText('None')).toBeInTheDocument();
    expect(screen.queryByTestId(`admin-access-token-ends-${stale.id}`)).toBeNull();
    expect(row).not.toHaveTextContent('Ends on');
  }, T);

  it('goes back to the last page that exists when tokens went away behind a later page', async () => {
    const user = userEvent.setup();
    const template = getListAdministrationAccessTokensResponseMock().rows[0]!;
    const tokens = (count: number) => Array.from({ length: count }, (_, index) => ({ ...template, id: `tok-${index}` }));
    let total = 60;
    const offsets: number[] = [];
    server.use(
      http.get('*/console/access/tokens', ({ request }) => {
        const offset = Number(new URL(request.url).searchParams.get('offset') ?? '0');
        offsets.push(offset);
        return HttpResponse.json({ total, rows: tokens(total).slice(offset, offset + 50) });
      }),
    );
    await mountAdmin('/access?tab=tokens');
    expect(await screen.findByTestId('admin-access-tokens-pager')).toHaveTextContent('1–50 of 60');

    // Twenty tokens are revoked before the reader asks for the second page.
    total = 40;
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByTestId('admin-access-token-tok-39')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-access-tokens-pager')).toBeNull();
    expect(offsets.slice(offsets.indexOf(50))).toEqual([50, 0]);
  }, T);
});
