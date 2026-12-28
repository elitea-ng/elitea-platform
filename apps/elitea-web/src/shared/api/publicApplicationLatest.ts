/**
 * The latest PUBLISHED version of a catalogue agent or pipeline, read through the public route
 * (`GET /elitea_core/public_application/prompt_lib/{applicationID}`, no project in the path).
 *
 * Why not the project-scoped read: `GET /application/prompt_lib/{projectID}/{applicationID}` is gated by
 * `application.details` in THAT project, which the server resolves from the caller's roles in it (a person who is
 * not a member holds nothing there and is refused with 403). Most people are not members of the public project, and
 * the public route is open to every signed-in person, so a public entity is read here (issue 3962).
 *
 * The route without a version name answers the newest published version; the generated client carries only the
 * variant with a name, and a published version has the name its publisher chose, not a fixed one. Request errors
 * are thrown by `eliteaFetch` and arrive as the query's `error`: a caller shows them, never an empty form.
 */
import { useQuery, type UseQueryOptions } from '@tanstack/react-query';

import type { ApplicationVersionDetail } from '@/shared/api/generated/model';
import { eliteaFetch } from '@/shared/api/generated/mutator';
import type { AgentId } from '@elitea/client-core/ids';

interface PublicApplicationLatest {
  readonly id?: string;
  readonly name?: string;
  readonly description?: string;
  readonly version_details?: ApplicationVersionDetail;
}

export interface PublicApplicationLatestEnvelope {
  readonly data: PublicApplicationLatest;
  readonly status: number;
}

const getPublicApplicationLatestQueryKey = (applicationId: AgentId | undefined) =>
  ['public-application-latest', applicationId] as const;

export function getPublicApplicationLatestQueryOptions<
  TData = PublicApplicationLatestEnvelope,
  TError = unknown,
>(
  applicationId: AgentId | undefined,
  options?: {
    query?: Partial<UseQueryOptions<PublicApplicationLatestEnvelope, TError, TData>>;
  },
) {
  const queryOptions = options?.query;
  return {
    queryKey: queryOptions?.queryKey ?? getPublicApplicationLatestQueryKey(applicationId),
    enabled: applicationId !== undefined,
    queryFn: ({ signal }) =>
      eliteaFetch<PublicApplicationLatestEnvelope>(
        `/elitea_core/public_application/prompt_lib/${encodeURIComponent(String(applicationId))}`,
        { signal },
      ),
    ...queryOptions,
  } as UseQueryOptions<PublicApplicationLatestEnvelope, TError, TData>;
}

export function usePublicApplicationLatest(applicationId: AgentId | undefined, enabled: boolean) {
  return useQuery(
    getPublicApplicationLatestQueryOptions(applicationId, {
      query: {
        enabled: enabled && applicationId !== undefined,
        select: (envelope) => envelope.data,
      },
    }),
  );
}
