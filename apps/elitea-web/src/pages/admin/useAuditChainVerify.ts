/**
 * The click-only integrity check of the Audit Trail (ADR-0058 E10.7, issue
 * 2479): one bounded walk of the audit hash chain per click, through the
 * generated `verifyAuditChain`. Nothing runs on mount, a second click while a
 * walk is in flight is ignored, and every walk asks for at most
 * `AUDIT_CHAIN_VERIFY_LIMIT` rows; a longer chain is continued from
 * `next_from` by another click.
 */
import { useCallback, useRef, useState } from 'react';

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
  const [pending, setPending] = useState(false);
  // The in-flight flag the handlers read: state lags a render, a ref does not,
  // so two clicks in one frame still start one walk.
  const inFlight = useRef(false);
  // A GET kept out of the query cache (one walk per click), so a plain call,
  // not a mutation hook: it writes nothing.
  const walk = useCallback((from: number | undefined, carried: number) => {
    if (inFlight.current) return;
    inFlight.current = true;
    setPending(true);
    verifyAuditChain({ limit: AUDIT_CHAIN_VERIFY_LIMIT, ...(from === undefined ? {} : { from }) })
      .then((response) => {
        setOutcome(response.status === 200 ? chainOutcome(response.data, carried) : { kind: 'failed' });
      })
      .catch(() => setOutcome({ kind: 'failed' }))
      .finally(() => {
        inFlight.current = false;
        setPending(false);
      });
  }, []);
  const onVerify = useCallback(() => walk(undefined, 0), [walk]);
  const partial = outcome?.kind === 'partial' ? outcome : null;
  const onContinue = useCallback(() => {
    if (partial?.report.next_from != null) walk(partial.report.next_from, partial.checked);
  }, [partial, walk]);
  return { outcome, pending, onVerify, onContinue };
}
