/**
 * #4029, #4044: which toolkit participants (and the toolkits of agent and pipeline participants) of this chat name a credential that no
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
import { parseObjectId } from '@elitea/client-core/ids';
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
  return parseObjectId(id) ?? undefined;
}

interface Checked {
  readonly key: string;
  readonly reference: ToolkitCredentialReference;
  readonly lookupProjectId: string;
}

/**
 * The settings blobs a participant holds a credential reference in: a toolkit's own, or (#4044) those of the
 * toolkits an agent or pipeline attaches (`version_details.tools[].settings`, as the agent page reads them).
 */
function settingsOf(participant: ToolkitParticipantKeyed): readonly unknown[] {
  if (participant.entityName === ChatParticipantType.Toolkits) return [participant.details?.['settings']];
  if (participant.entityName !== ChatParticipantType.Applications && participant.entityName !== ChatParticipantType.Pipelines) return [];
  const tools = (participant.details?.['version_details'] as { readonly tools?: unknown } | undefined)?.tools;
  if (!Array.isArray(tools)) return [];
  return tools.map((tool: unknown) => (typeof tool === 'object' && tool !== null ? (tool as { readonly settings?: unknown }).settings : undefined));
}

/** @public The references to check, with the project each one must be found in. Pure; exported for its test. */
export function credentialChecks(
  participants: readonly ToolkitParticipantKeyed[],
  personalProjectId: string | undefined,
): readonly Checked[] {
  const checks: Checked[] = [];
  for (const participant of participants) {
    for (const settings of settingsOf(participant)) {
      const reference = readToolkitCredentialReference(settings);
      if (reference === null) continue;
      const lookupProjectId = reference.isPrivate ? personalProjectId : participant.projectId;
      if (lookupProjectId === undefined || lookupProjectId === '') continue;
      checks.push({ key: participant.key, reference, lookupProjectId });
    }
  }
  return checks;
}

/** The panel's sentence for a toolkit whose credential is gone. */
function credentialNotFoundText(title: string): string {
  return t('chat-participants.warning.credentialNotFound', 'Credential {{title}} is not found.', { title });
}

/** Status key → the reason to show, for every toolkit, agent or pipeline participant with a toolkit whose credential is gone. */
export function useToolkitCredentialIssues(
  participants: readonly ToolkitParticipantKeyed[],
): ReadonlyMap<string, string> {
  const personalProjectId = usePersonalProjectId();
  const checks = useMemo(() => credentialChecks(participants, personalProjectId), [participants, personalProjectId]);
  // One read per project, keyed by the titles its toolkits name: a toolkit
  // saved with another credential asks again instead of reusing a list read
  // before that credential existed.
  const lookups = useMemo(() => {
    const byProject = new Map<string, Set<string>>();
    for (const check of checks) {
      const titles = byProject.get(check.lookupProjectId) ?? new Set<string>();
      titles.add(check.reference.eliteaTitle);
      byProject.set(check.lookupProjectId, titles);
    }
    return [...byProject].map(([projectId, titles]) => ({ projectId, titles: [...titles].sort() }));
  }, [checks]);
  const projects = useMemo(() => lookups.map((lookup) => lookup.projectId), [lookups]);
  // `combine` keeps the list referentially stable while no read changes, so
  // the map below (and the context value built on it) is not rebuilt per render.
  const titles = useQueries({
    queries: lookups.map(({ projectId, titles: named }) => ({
      queryKey: credentialTitlesQueryKey(projectId, named),
      queryFn: ({ signal }: { signal: AbortSignal }) => fetchCredentialTitles(projectId, signal),
    })),
    // A capped read (null) gives no verdict, like one still in flight.
    combine: (results) => results.map((result) => result.data ?? undefined),
  });
  return useMemo(() => {
    const titlesByProject = new Map(projects.map((projectId, index) => [projectId, titles[index]]));
    const issues = new Map<string, string>();
    for (const check of checks) {
      // An agent can attach several toolkits: its row names the first one whose credential is gone.
      if (!issues.has(check.key) && isToolkitCredentialMissing(check.reference, titlesByProject.get(check.lookupProjectId))) {
        issues.set(check.key, credentialNotFoundText(check.reference.eliteaTitle));
      }
    }
    return issues;
  }, [checks, projects, titles]);
}
