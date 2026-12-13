/**
 * The Audit Trail integrity control (ADR-0058 E10.7, issue 2479): hidden
 * without `audit_trail_view`, nothing asked on mount, one bounded walk per
 * click, and a walk the bound stopped is "partially verified", never
 * "verified". The answers are the v2.yaml examples of verifyAuditChain (the
 * generated mock serves `holds`; `partial` and `broken` are its siblings).
 */
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, delay, http } from 'msw';

import { getVerifyAuditChainResponseMock } from '@/shared/api/generated/admin/admin.msw';
import type { AuditChainVerification } from '@/shared/api/generated/model';
import { server } from '@/test/setup';

import { AuditChainVerify } from './AuditChainVerify';
import { setActions, setUpAccess, tearDownAccess } from './__tests__/accessHarness';
import { renderAdminRoute } from './__tests__/testRouter';
import { AUDIT_CHAIN_VERIFY_LIMIT } from './useAuditChainVerify';

const HOLDS = getVerifyAuditChainResponseMock();
const PARTIAL: AuditChainVerification = {
  ...HOLDS,
  from: 1,
  checked: 100000,
  head_seq: 250000,
  pruned_through: 0,
  truncated: true,
  next_from: 100001,
  unchained: 0,
};
const BROKEN: AuditChainVerification = {
  ...HOLDS,
  ok: false,
  from: 1,
  checked: 811,
  pruned_through: 0,
  unchained: 0,
  break: { partition_seq: 812, row_id: 90412, reason: 'hash does not match the event content' },
};

// The `erased` example: rows of deleted people whose email was erased
// (ADR-0058 E11.1c, issue 2710).
const ERASED: AuditChainVerification = { ...HOLDS, from: 1, checked: 6507, pruned_through: 0, unchained: 0, erased: 3 };

// The `reanchored` example: a break an operator re-anchored (ADR-0058
// E4.15b, client contract 1.119).
const REANCHORED: AuditChainVerification = {
  ...HOLDS,
  checked: 5306,
  acknowledged_breaks: [
    { break_sequence: 2812, acknowledged_at_sequence: 2815, link_id: 3, key_id: 'checkpoint-2026-11' },
  ],
};

let asked: URL[] = [];

function answer(...bodies: AuditChainVerification[]): void {
  server.use(
    http.get('*/elitea_core/audit_chain_verify/administration', async ({ request }) => {
      asked.push(new URL(request.url));
      await delay(20);
      return HttpResponse.json(bodies[Math.min(asked.length - 1, bodies.length - 1)]);
    }),
  );
}

beforeEach(() => {
  asked = [];
  setUpAccess();
});

afterEach(() => tearDownAccess());

describe('Admin › Audit Trail › Verify integrity', () => {
  it('is not offered without the audit trail permission', async () => {
    setActions(['access_read']);
    answer(HOLDS);
    renderAdminRoute(<AuditChainVerify />);
    // The console document has arrived once another holder renders; give it a turn.
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(screen.queryByTestId('admin-audit-verify')).not.toBeInTheDocument();
    expect(asked).toHaveLength(0);
  });

  it('asks nothing on mount and walks once, bounded, per click', async () => {
    setActions(['audit_trail_view']);
    answer(HOLDS);
    const user = userEvent.setup();
    renderAdminRoute(<AuditChainVerify />);
    const button = await screen.findByTestId('admin-audit-verify');
    expect(asked).toHaveLength(0);

    await user.click(button);
    // In flight: the control is disabled, so a second walk cannot start.
    expect(button).toBeDisabled();
    const result = await screen.findByTestId('admin-audit-verify-result');
    expect(result).toHaveTextContent(`Verified: ${HOLDS.checked} rows hold`);
    expect(asked).toHaveLength(1);
    expect(asked[0]?.searchParams.get('limit')).toBe(String(AUDIT_CHAIN_VERIFY_LIMIT));
    expect(asked[0]?.searchParams.has('from')).toBe(false);
  });

  it('reads a truncated walk as partially verified and continues from next_from', async () => {
    setActions(['audit_trail_view']);
    answer(PARTIAL, HOLDS);
    const user = userEvent.setup();
    renderAdminRoute(<AuditChainVerify />);
    await user.click(await screen.findByTestId('admin-audit-verify'));

    const result = await screen.findByTestId('admin-audit-verify-result');
    expect(result).toHaveTextContent('Partially verified');
    expect(result).not.toHaveTextContent(/^Verified/);

    await user.click(screen.getByTestId('admin-audit-verify-continue'));
    await waitFor(() => expect(screen.getByTestId('admin-audit-verify-result')).toHaveTextContent('Verified:'));
    // The rows of both walks, not only the last one's.
    expect(screen.getByTestId('admin-audit-verify-result')).toHaveTextContent(
      `Verified: ${PARTIAL.checked + HOLDS.checked} rows hold`,
    );
    expect(asked[1]?.searchParams.get('from')).toBe('100001');
    expect(screen.queryByTestId('admin-audit-verify-continue')).not.toBeInTheDocument();
  });

  it('counts the erased rows apart from the rows that verified', async () => {
    setActions(['audit_trail_view']);
    answer(ERASED);
    const user = userEvent.setup();
    renderAdminRoute(<AuditChainVerify />);
    await user.click(await screen.findByTestId('admin-audit-verify'));

    const result = await screen.findByTestId('admin-audit-verify-result');
    expect(result).toHaveTextContent('Verified: 6507 rows hold');
    expect(result).toHaveTextContent('3 rows of deleted users had their email erased');
  });

  it('says nothing about erasure when no row was erased', async () => {
    setActions(['audit_trail_view']);
    answer({ ...HOLDS, erased: 0 });
    const user = userEvent.setup();
    renderAdminRoute(<AuditChainVerify />);
    await user.click(await screen.findByTestId('admin-audit-verify'));
    expect(await screen.findByTestId('admin-audit-verify-result')).not.toHaveTextContent('erased');
  });

  it('names the re-anchored positions it did not check', async () => {
    setActions(['audit_trail_view']);
    answer(REANCHORED);
    const user = userEvent.setup();
    renderAdminRoute(<AuditChainVerify />);
    await user.click(await screen.findByTestId('admin-audit-verify'));

    const result = await screen.findByTestId('admin-audit-verify-result');
    expect(result).toHaveTextContent('Verified: 5306 rows hold');
    expect(result).toHaveTextContent('Re-anchored: positions 2812–2815 were acknowledged by a signed chain link');
  });

  it('says nothing about a re-anchor when none was acknowledged', async () => {
    setActions(['audit_trail_view']);
    answer(HOLDS);
    const user = userEvent.setup();
    renderAdminRoute(<AuditChainVerify />);
    await user.click(await screen.findByTestId('admin-audit-verify'));
    expect(await screen.findByTestId('admin-audit-verify-result')).not.toHaveTextContent('Re-anchored');
  });

  it('names the first break, never as verified', async () => {
    setActions(['audit_trail_view']);
    answer(BROKEN);
    const user = userEvent.setup();
    renderAdminRoute(<AuditChainVerify />);
    await user.click(await screen.findByTestId('admin-audit-verify'));

    const result = await screen.findByTestId('admin-audit-verify-result');
    expect(result).toHaveTextContent('Chain broken at position 812 (row 90412, hash does not match the event content)');
    expect(result).not.toHaveTextContent('Verified');
  });

  it('says the check could not run when the server refuses it', async () => {
    setActions(['audit_trail_view']);
    server.use(
      http.get('*/elitea_core/audit_chain_verify/administration', () =>
        HttpResponse.json({ error: 'unavailable' }, { status: 503 }),
      ),
    );
    const user = userEvent.setup();
    renderAdminRoute(<AuditChainVerify />);
    await user.click(await screen.findByTestId('admin-audit-verify'));
    expect(await screen.findByTestId('admin-audit-verify-result')).toHaveTextContent('could not run');
  });
});
