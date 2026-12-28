/**
 * The access posture (ADR-0059 decision 8, "Posture"; R2.14c, issue 2608):
 * `GET /console/access/posture`, the checks of the roles, the tokens and
 * break-glass, each with its severity, state, text and facts.
 *
 * The call is orval's (`getAccessPosture`); this module peels the envelope
 * and answers its state. A read that failed is `error`, never an empty list:
 * an empty posture list reads as "all good" (decision 6, failure states).
 *
 * The Security signals posture card (ADR-0058 E5.3, issue 2405) reads it too,
 * with two options: `enabled` (it asks only a stated holder of `access_read`,
 * so it never causes a refusal, which would be a signal about the viewer)
 * and `absentOn404` (a server without the route answers `absent`, not an
 * error).
 */
import { useQuery } from '@tanstack/react-query';

import { getAccessPosture, getGetAccessPostureQueryKey } from '@/shared/api/generated/admin/admin';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import type { AccessPosture, AccessPostureCheck } from '@/shared/api/generated/model';

export type { AccessPosture, AccessPostureCheck };

/** The severities of a check, most severe first. */
export const POSTURE_SEVERITIES = ['fail', 'warn', 'info'] as const;

export type PostureSeverity = (typeof POSTURE_SEVERITIES)[number];

export interface AccessPostureRead {
  /**
   * `pending` until the first answer; `error` when the read failed (a retry
   * may answer); `skipped` when not `enabled` (nothing was asked); `absent`
   * when the route answered 404 and the read was `absentOn404`.
   */
  readonly status: 'skipped' | 'pending' | 'absent' | 'error' | 'success';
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

function isNotFound(error: unknown): boolean {
  return error instanceof EliteaApiError && error.failure.kind === 'http' && error.failure.status === 404;
}

/** A read that answers `null` for a 404: a server without the route. */
async function readPostureOrAbsent(signal: AbortSignal): Promise<AccessPosture | null> {
  try {
    return await readPosture(signal);
  } catch (error) {
    if (isNotFound(error)) return null;
    throw error;
  }
}

export interface AccessPostureOptions {
  /** False: no request is sent and the read is `skipped`. Default true. */
  readonly enabled?: boolean;
  /** True: a 404 answers `absent` and shows no error. Default false. */
  readonly absentOn404?: boolean;
}

/** Reads the access posture. */
export function useAccessPosture({ enabled = true, absentOn404 = false }: AccessPostureOptions = {}): AccessPostureRead {
  const query = useQuery({
    // The two readers keep two entries: only one caches a 404 as `null`.
    queryKey: absentOn404 ? [...getGetAccessPostureQueryKey(), 'absent-on-404'] : getGetAccessPostureQueryKey(),
    queryFn: ({ signal }): Promise<AccessPosture | null> =>
      absentOn404 ? readPostureOrAbsent(signal) : readPosture(signal),
    enabled,
  });
  const retry = (): void => {
    void query.refetch();
  };
  if (!enabled) return { status: 'skipped', posture: undefined, retry };
  if (query.isPending) return { status: 'pending', posture: undefined, retry };
  if (query.isError) return { status: 'error', posture: undefined, retry };
  if (query.data === null) return { status: 'absent', posture: undefined, retry };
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
