/**
 * Issue 3721: the agent page's toolkit card warns when the toolkit's credential
 * fails, as the first platform's card did.
 *
 * The version validator (`GET .../version_validator/prompt_lib/...`) answers
 * `toolkit_errors`: one entry per attached toolkit whose credential does not
 * resolve or that the provider rejected, keyed by `loc[1]`, the toolkit's
 * `elitea_tools.id`. The server runs the toolkit page's own connection check, so
 * the card and the toolkit page agree. This hook reads the SAME query the
 * editor's `ApplicationValidator` already runs (same key, one request per
 * version) and picks this row's entry.
 *
 * `revalidate` refetches it: the card's refresh button, so a fixed credential
 * clears the warning without reloading the page.
 */
import { useCallback, useMemo } from 'react';

import { useQuery } from '@tanstack/react-query';

import { getValidateApplicationVersionQueryOptions } from '@/shared/api/generated/applications/applications';
import type { VersionToolkitError } from '@/shared/api/generated/model';
import { wireId, type AgentId, type ToolkitId, type VersionId } from '@elitea/client-core/ids';

interface ToolkitValidationScope {
  readonly projectId: string | undefined;
  readonly applicationId: AgentId | undefined;
  readonly versionId: VersionId | undefined;
}

export interface ToolkitValidationError {
  /** The sentence the server wrote for the card (never provider text or secret material). */
  readonly message: string;
  readonly revalidate: () => void;
}

/** The entry for one toolkit id, or `undefined`. `loc[1]` is a number on the wire and the row id may be a string, so both compare as text. */
function findToolkitError(
  errors: readonly VersionToolkitError[] | undefined,
  toolkitId: ToolkitId | undefined,
): VersionToolkitError | undefined {
  if (errors === undefined || toolkitId === undefined) return undefined;
  return errors.find((entry) => entry.loc[1] !== undefined && String(entry.loc[1]) === String(toolkitId) && entry.msg !== '');
}

export function useToolkitValidationError(
  scope: ToolkitValidationScope,
  toolkitId: ToolkitId | undefined,
): ToolkitValidationError | null {
  const { projectId, applicationId, versionId } = scope;
  const enabled = projectId !== undefined && applicationId !== undefined && versionId !== undefined;
  const query = useQuery(
    getValidateApplicationVersionQueryOptions(projectId ?? '', wireId(applicationId ?? 0), wireId(versionId ?? 0), {
      query: { enabled },
    }),
  );
  const { refetch } = query;
  const revalidate = useCallback(() => {
    void refetch();
  }, [refetch]);

  // A non-200 answer is thrown by the client, so `status` is 200 here in
  // practice; the narrowing is what the generated union needs.
  const answer = query.data;
  const errors = answer?.status === 200 ? answer.data.toolkit_errors : undefined;
  const entry = findToolkitError(errors, toolkitId);
  return useMemo(() => (entry === undefined ? null : { message: entry.msg, revalidate }), [entry, revalidate]);
}
