/**
 * The click-only integrity check of the Audit Trail (ADR-0058 E10.7, issue
 * 2479): one bounded walk of the audit hash chain per click, through the
 * generated `verifyAuditChain`. Nothing runs on mount, a second click while a
 * walk is in flight is ignored, and every walk asks for at most
 * `AUDIT_CHAIN_VERIFY_LIMIT` rows; a longer chain is continued from
 * `next_from` by another click.
 */
import { useCallback, useState } from 'react';

import { useMutation } from '@tanstack/react-query';

import { verifyAuditChain } from '@/shared/api/generated/admin/admin';
import type { AuditChainVerification } from '@/shared/api/generated/model';

/** Rows per click: the server default, well under its 1,000,000 cap. */
export const AUDIT_CHAIN_VERIFY_LIMIT = 100_000;

/**
 * What the last walk showed. `partial` is a walk the row bound stopped
 * before the head: everything it checked held, the rest is not verified yet.
 * It is never shown as verified.
 */
export type AuditChainOutcome =
  | { readonly kind: 'verified' | 'partial' | 'broken'; readonly report: AuditChainVerification; readonly checked: number }
  | { readonly kind: 'failed' };

/** `carried`: the rows the earlier walks of a continued check verified. */
function chainOutcome(report: AuditChainVerification, carried: number): AuditChainOutcome {
  const checked = carried + report.checked;
  if (!report.ok || report.break !== null) return { kind: 'broken', report, checked };
  if (report.truncated) return { kind: 'partial', report, checked };
  return { kind: 'verified', report, checked };
}

export interface AuditChainVerifyState {
  readonly outcome: AuditChainOutcome | null;
  readonly pending: boolean;
  /** Walks from the start (the prune anchor). */
  readonly onVerify: () => void;
  /** Walks on from where a partial walk stopped; a no-op otherwise. */
  readonly onContinue: () => void;
}

export function useAuditChainVerify(): AuditChainVerifyState {
  const [outcome, setOutcome] = useState<AuditChainOutcome | null>(null);
  const walk = useMutation({
    mutationFn: async (from: number | undefined) => {
      const response = await verifyAuditChain({
        limit: AUDIT_CHAIN_VERIFY_LIMIT,
        ...(from === undefined ? {} : { from }),
      });
      if (response.status !== 200) throw new Error(`verify ${response.status}`);
      return response.data;
    },
    onSuccess: (report, from) =>
      setOutcome((previous) =>
        chainOutcome(report, from !== undefined && previous?.kind === 'partial' ? previous.checked : 0),
      ),
    onError: () => setOutcome({ kind: 'failed' }),
  });
  const { mutate, isPending } = walk;
  const onVerify = useCallback(() => {
    if (!isPending) mutate(undefined);
  }, [isPending, mutate]);
  const nextFrom = outcome?.kind === 'partial' ? outcome.report.next_from : null;
  const onContinue = useCallback(() => {
    if (!isPending && nextFrom !== null) mutate(nextFrom);
  }, [isPending, mutate, nextFrom]);
  return { outcome, pending: isPending, onVerify, onContinue };
}
