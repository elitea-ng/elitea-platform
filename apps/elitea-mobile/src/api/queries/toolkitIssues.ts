import { useQuery } from '@tanstack/react-query';
import { useMemo } from 'react';
import {
  collectCredentialTitles,
  isToolkitCredentialMissing,
  readToolkitCredentialReference,
  type CredentialTitleSource,
  type ToolkitCredentialReference,
} from '@elitea/client-core/toolkit';

import { sessionApiClient, type ApiClient } from '@/api/client';
import { queryKeys } from '@/api/queries/keys';
import type { Participant } from '@/api/queries/participants';
import { fetchToolkitRecord, toolkitSettingsOf } from '@/api/queries/wikis';
import { participantName } from '@/features/chat/messageModel';
import { leftOutToolkitReasons } from '@/features/chat/skippedNotice';
import { type ObjectId, wireId } from '@/api/ids';

/**
 * Why an attached toolkit cannot run (#4010), for the participants sheet:
 *
 * - the newest answer left it out, and the worker said why (the answer's
 *   `skipped_capabilities`, #3592): an unported type, a refused setting, a
 *   deleted credential (`toolkit.credential_unavailable`, #4028);
 * - before any answer, or for a credential deleted since: the toolkit's
 *   settings name a credential (`<type>_configuration.elitea_title`) that its
 *   project no longer has, the check the web panel makes (#4029) with the
 *   rule client-core shares. A private reference is looked up in the
 *   caller's personal project; one that cannot be checked is not marked, and
 *   a project with more credentials than the read covers gives no verdict.
 */

const CREDENTIAL_PAGE_SIZE = 500;
/** 20 pages of 500: past it the read gives no verdict rather than a partial one. */
const MAX_CREDENTIAL_PAGES = 20;
/** The most toolkit participants one sheet checks. */
const MAX_CHECKED_TOOLKITS = 20;

const asId = (value: unknown): number | null => {
  const id = typeof value === 'string' && /^\d{1,15}$/.test(value) ? Number(value) : value;
  return typeof id === 'number' && Number.isSafeInteger(id) && id > 0 ? id : null;
};

/** Every credential title the project answers to (its own and the ones shared into it), or null past the read's cap. */
export async function fetchCredentialTitles(projectId: ObjectId, client: ApiClient = sessionApiClient(), signal?: AbortSignal): Promise<ReadonlySet<string> | null> {
  const own: CredentialTitleSource[] = [];
  const shared: CredentialTitleSource[] = [];
  let ownMore = true;
  let sharedMore = true;
  for (let page = 0; page < MAX_CREDENTIAL_PAGES && (ownMore || sharedMore); page += 1) {
    const { data, response } = await client.GET('/configurations/configurations/{project_id}', {
      params: {
        path: { project_id: String(projectId) },
        query: {
          section: ['credentials'],
          include_shared: true,
          limit: CREDENTIAL_PAGE_SIZE,
          offset: own.length,
          shared_limit: CREDENTIAL_PAGE_SIZE,
          shared_offset: shared.length,
        },
      },
      signal,
    });
    if (!response.ok) throw new Error(`credentials: HTTP ${response.status}`);
    const ownItems: CredentialTitleSource[] = ownMore ? ((data?.items ?? []) as CredentialTitleSource[]) : [];
    const sharedItems: CredentialTitleSource[] = sharedMore ? ((data?.shared?.items ?? []) as CredentialTitleSource[]) : [];
    own.push(...ownItems);
    shared.push(...sharedItems);
    ownMore = ownMore && more(own.length, ownItems.length, data?.total);
    sharedMore = sharedMore && more(shared.length, sharedItems.length, data?.shared?.total);
  }
  if (ownMore || sharedMore) return null;
  return collectCredentialTitles([...own, ...shared]);
}

/** More rows remain when the total is above what was read, or (no total) when the page came back full. */
function more(read: number, pageLength: number, total: number | undefined): boolean {
  if (typeof total === 'number') return read < total && pageLength > 0;
  return pageLength >= CREDENTIAL_PAGE_SIZE;
}

interface ToolkitRef {
  participantId: number;
  toolkitId: ObjectId;
  projectId: ObjectId;
}

/** The toolkit participants a sheet checks: their toolkit and the project it lives in. */
export function toolkitRefs(participants: readonly Participant[], conversationProjectId: ObjectId): ToolkitRef[] {
  return participants
    .filter((p) => p?.entity_name === 'toolkit')
    .flatMap((p) => {
      const meta = (p.entity_meta ?? {}) as Record<string, unknown>;
      const toolkitId = asId(meta.id);
      return toolkitId === null ? [] : [{ participantId: p.id, toolkitId, projectId: asId(meta.project_id) ?? conversationProjectId }];
    })
    .slice(0, MAX_CHECKED_TOOLKITS);
}

/** The sentence for a toolkit whose credential is gone (web's `chat-participants.warning.credentialNotFound`). */
export function credentialNotFoundText(title: string): string {
  return `Credential ${title} is not found.`;
}

/** Participant id → why its toolkit's credential is missing. */
export async function fetchCredentialIssues(
  refs: readonly ToolkitRef[],
  personalProjectId: ObjectId | null,
  client: ApiClient = sessionApiClient(),
  signal?: AbortSignal,
): Promise<Map<number, string>> {
  const checks: { participantId: number; reference: ToolkitCredentialReference; lookup: ObjectId }[] = [];
  for (const ref of refs) {
    const record = await fetchToolkitRecord(ref.projectId, ref.toolkitId, client, signal).catch(() => null);
    const reference = readToolkitCredentialReference(toolkitSettingsOf(record));
    const lookup = reference?.isPrivate ? personalProjectId : ref.projectId;
    if (reference !== null && lookup !== null) checks.push({ participantId: ref.participantId, reference, lookup });
  }
  const titles = new Map<ObjectId, ReadonlySet<string> | undefined>();
  for (const project of new Set(checks.map((check) => check.lookup))) {
    // A failed read is not evidence: that project's toolkits are not marked.
    titles.set(project, (await fetchCredentialTitles(project, client, signal).catch(() => null)) ?? undefined);
  }
  const issues = new Map<number, string>();
  for (const check of checks) {
    if (isToolkitCredentialMissing(check.reference, titles.get(check.lookup))) {
      issues.set(check.participantId, credentialNotFoundText(check.reference.eliteaTitle));
    }
  }
  return issues;
}

/**
 * Participant id → why that toolkit cannot run: the newest answer's own
 * reason first (what the worker actually did), else the credential check.
 */
export function mergeToolkitIssues(
  participants: readonly Participant[],
  newestSkipped: unknown,
  credentialIssues: ReadonlyMap<number, string> | undefined,
): Map<number, string> {
  const leftOut = leftOutToolkitReasons(newestSkipped);
  const issues = new Map<number, string>();
  for (const participant of participants) {
    if (participant?.entity_name !== 'toolkit') continue;
    const name = participantName(participant);
    const reason = (name === null ? undefined : leftOut.get(name)) ?? credentialIssues?.get(participant.id);
    if (reason !== undefined) issues.set(participant.id, reason.replace(/\.?$/, '.'));
  }
  return issues;
}

const NO_ISSUES: ReadonlyMap<number, string> = new Map();

/**
 * Participant id → why its toolkit cannot run, worked out only while `enabled` (the sheet is
 * open): a closed sheet costs nothing per streamed frame, and the map keeps its identity until
 * its inputs change.
 */
export function useToolkitIssues(
  projectId: ObjectId | null,
  participants: readonly Participant[],
  newestSkipped: unknown,
  personalProjectId: ObjectId | null,
  enabled: boolean,
): ReadonlyMap<number, string> {
  const refs = useMemo(() => (projectId === null || !enabled ? [] : toolkitRefs(participants, projectId)), [participants, projectId, enabled]);
  const credential = useQuery({
    queryKey: [...queryKeys.projectRoot(projectId ?? 0), 'toolkit-issues', refs.map((r) => `${r.participantId}:${r.projectId}:${r.toolkitId}`).join(','), personalProjectId ?? 0],
    enabled: enabled && refs.length > 0,
    retry: false,
    staleTime: 30_000,
    queryFn: ({ signal }) => fetchCredentialIssues(refs, personalProjectId, sessionApiClient(), signal),
  });
  return useMemo(
    () => (enabled ? mergeToolkitIssues(participants, newestSkipped, credential.data) : NO_ISSUES),
    [enabled, participants, newestSkipped, credential.data],
  );
}
