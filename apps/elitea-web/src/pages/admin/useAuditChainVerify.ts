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
import type { AuditChainVerification, ChainAcknowledgedBreak } from '@/shared/api/generated/model';

/** Rows per click: the server default, well under its 1,000,000 cap. */
export const AUDIT_CHAIN_VERIFY_LIMIT = 100_000;

/**
 * What the last walk showed. `partial` is a walk the row bound stopped
 * before the head: everything it checked held, the rest is not verified yet.
 * It is never shown as verified.
 */
export type AuditChainOutcome =
  | {
      readonly kind: 'verified' | 'partial' | 'broken';
      readonly report: AuditChainVerification;
      readonly checked: number;
      /**
       * Rows whose email was erased with a deleted account (ADR-0058 E11.1c):
       * their link held, their content cannot be checked. 0 from a server
       * before client contract 1.91, which does not send the field.
       */
      readonly erased: number;
      /**
       * The re-anchored breaks the walks skipped (ADR-0058 E4.15b, client
       * contract 1.119): the rows from each break to its acknowledged
       * position are not checked. Empty from an older server.
       */
      readonly acknowledged: readonly ChainAcknowledgedBreak[];
    }
  | { readonly kind: 'failed' };

/** What the earlier walks of a continued check verified, found erased and skipped. */
interface Carried {
  readonly checked: number;
  readonly erased: number;
  readonly acknowledged: readonly ChainAcknowledgedBreak[];
}

const NOTHING_CARRIED: Carried = { checked: 0, erased: 0, acknowledged: [] };

function chainOutcome(report: AuditChainVerification, carried: Carried): AuditChainOutcome {
  const checked = carried.checked + report.checked;
  const erased = carried.erased + (report.erased ?? 0);
  const acknowledged = [...carried.acknowledged, ...(report.acknowledged_breaks ?? [])];
  if (!report.ok || report.break !== null) return { kind: 'broken', report, checked, erased, acknowledged };
  if (report.truncated) return { kind: 'partial', report, checked, erased, acknowledged };
  return { kind: 'verified', report, checked, erased, acknowledged };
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
  const walk = useCallback((from: number | undefined, carried: Carried) => {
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
  const onVerify = useCallback(() => walk(undefined, NOTHING_CARRIED), [walk]);
  const partial = outcome?.kind === 'partial' ? outcome : null;
  const onContinue = useCallback(() => {
    if (partial?.report.next_from != null) walk(partial.report.next_from, partial);
  }, [partial, walk]);
  return { outcome, pending, onVerify, onContinue };
}
