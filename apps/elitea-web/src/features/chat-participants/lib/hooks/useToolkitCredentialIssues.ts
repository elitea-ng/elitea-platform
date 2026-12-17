/**
 * #4029: which toolkit participants of this chat name a credential that no
 * longer exists, and the sentence the panel shows for each.
 *
 * A toolkit stores its credential choice in its own settings as
 * `<type>_configuration: {elitea_title, private}` (`entities/credential`'s
 * `readToolkitCredentialReference`). The panel already fetches every
 * participant's toolkit record (`ParticipantDetailsContext`), so the check is
 * one credential-title read per project, shared by every row through the
 * query cache, as the agent page's tool card does (#937).
 *
 * A private reference names a credential in the signed-in user's PERSONAL
 * project, any other one a credential in the toolkit's project. With no
 * personal project known, a private reference is not checked: a read that
 * was not made is not evidence. An in-flight or failed read reports nothing.
 */
import { useMemo } from 'react';

import { useQueries } from '@tanstack/react-query';

import { isToolkitCredentialMissing, readToolkitCredentialReference } from '@/entities/credential';
import type { ToolkitCredentialReference } from '@/entities/credential';
import { useGetCurrentAuthor } from '@/shared/api/generated/social/social';
import { t } from '@/shared/i18n';

import { credentialTitlesQueryKey, fetchCredentialTitles } from '../../api/credentialTitles';
import { ChatParticipantType } from '../../model/constants';

interface ToolkitParticipantKeyed {
  /** The participant's status key (`ParticipantDetailsContext`'s cache key). */
  readonly key: string;
  /** The toolkit's project. */
  readonly projectId: string;
  /** The fetched toolkit record (`settings` is read). */
  readonly details: Readonly<Record<string, unknown>> | undefined;
  readonly entityName: unknown;
}

/** The signed-in user's personal project, from the same author read the rail's user rows make. */
function usePersonalProjectId(): string | undefined {
  const query = useGetCurrentAuthor();
  const id = (query.data?.data as { readonly personal_project_id?: unknown } | undefined)?.personal_project_id;
  return typeof id === 'string' || typeof id === 'number' ? String(id) : undefined;
}

interface Checked {
  readonly key: string;
  readonly reference: ToolkitCredentialReference;
  readonly lookupProjectId: string;
}

/** @public The references to check, with the project each one must be found in. Pure; exported for its test. */
export function credentialChecks(
  participants: readonly ToolkitParticipantKeyed[],
  personalProjectId: string | undefined,
): readonly Checked[] {
  const checks: Checked[] = [];
  for (const participant of participants) {
    if (participant.entityName !== ChatParticipantType.Toolkits) continue;
    const reference = readToolkitCredentialReference(participant.details?.['settings']);
    if (reference === null) continue;
    const lookupProjectId = reference.isPrivate ? personalProjectId : participant.projectId;
    if (lookupProjectId === undefined || lookupProjectId === '') continue;
    checks.push({ key: participant.key, reference, lookupProjectId });
  }
  return checks;
}

/** The panel's sentence for a toolkit whose credential is gone. */
function credentialNotFoundText(title: string): string {
  return t('chat-participants.warning.credentialNotFound', 'Credential {{title}} is not found.', { title });
}

/** Status key → the reason to show, for every toolkit participant whose credential is gone. */
export function useToolkitCredentialIssues(
  participants: readonly ToolkitParticipantKeyed[],
): ReadonlyMap<string, string> {
  const personalProjectId = usePersonalProjectId();
  const checks = useMemo(() => credentialChecks(participants, personalProjectId), [participants, personalProjectId]);
  const projects = useMemo(() => [...new Set(checks.map((check) => check.lookupProjectId))], [checks]);
  // `combine` keeps the list referentially stable while no read changes, so
  // the map below (and the context value built on it) is not rebuilt per render.
  const titles = useQueries({
    queries: projects.map((projectId) => ({
      queryKey: credentialTitlesQueryKey(projectId),
      queryFn: ({ signal }: { signal: AbortSignal }) => fetchCredentialTitles(projectId, signal),
    })),
    combine: (results) => results.map((result) => result.data),
  });
  return useMemo(() => {
    const titlesByProject = new Map(projects.map((projectId, index) => [projectId, titles[index]]));
    const issues = new Map<string, string>();
    for (const check of checks) {
      if (isToolkitCredentialMissing(check.reference, titlesByProject.get(check.lookupProjectId))) {
        issues.set(check.key, credentialNotFoundText(check.reference.eliteaTitle));
      }
    }
    return issues;
  }, [checks, projects, titles]);
}
