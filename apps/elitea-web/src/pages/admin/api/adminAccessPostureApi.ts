/**
 * The access posture (ADR-0059 decision 8, "Posture"; R2.14c, issue 2608):
 * `GET /admin/access/posture`, the checks of the roles, the tokens and
 * break-glass, each with its severity, state, text and facts.
 *
 * The call is orval's (`getAccessPosture`); this module peels the envelope
 * and answers one of three states. A read that failed is `error`, never an
 * empty list: an empty posture list reads as "all good" (decision 6, failure
 * states).
 */
import { useQuery } from '@tanstack/react-query';

import { getAccessPosture, getGetAccessPostureQueryKey } from '@/shared/api/generated/admin/admin';
import type { AccessPosture, AccessPostureCheck } from '@/shared/api/generated/model';

export type { AccessPosture, AccessPostureCheck };

/** The severities of a check, most severe first. */
export const POSTURE_SEVERITIES = ['fail', 'warn', 'info'] as const;

export type PostureSeverity = (typeof POSTURE_SEVERITIES)[number];

export interface AccessPostureRead {
  /** `pending` until the first answer; `error` when the read failed (a retry may answer). */
  readonly status: 'pending' | 'error' | 'success';
  /** The list; set only on `success`. */
  readonly posture: AccessPosture | undefined;
  /** Reads the list again; the error state's retry calls it. */
  readonly retry: () => void;
}

async function readPosture(signal: AbortSignal): Promise<AccessPosture> {
  const response = await getAccessPosture({ signal });
  if (response.status !== 200) {
    throw new Error(`the access posture answered ${String(response.status)}`);
  }
  return response.data;
}

/** Reads the access posture. */
export function useAccessPosture(): AccessPostureRead {
  const query = useQuery({
    queryKey: getGetAccessPostureQueryKey(),
    queryFn: ({ signal }) => readPosture(signal),
  });
  const retry = (): void => {
    void query.refetch();
  };
  if (query.isPending) return { status: 'pending', posture: undefined, retry };
  if (query.isError) return { status: 'error', posture: undefined, retry };
  return { status: 'success', posture: query.data, retry };
}

/** The checks of one severity, in the server's order; an unknown severity is listed as `info`. */
export function checksOfSeverity(posture: AccessPosture, severity: PostureSeverity): AccessPostureCheck[] {
  return posture.checks.filter((check) => severityOf(check) === severity);
}

/** The severity of a check; one this build does not know reads as `info`, never as a failure. */
export function severityOf(check: AccessPostureCheck): PostureSeverity {
  return (POSTURE_SEVERITIES as readonly string[]).includes(check.severity)
    ? (check.severity as PostureSeverity)
    : 'info';
}
