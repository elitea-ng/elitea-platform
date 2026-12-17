/**
 * "Every saved credential title this project answers to", for the chat
 * participants panel's toolkit credential warning (#4029).
 *
 * Local copy of `features/agents/api/useProjectCredentialTitles.ts`'s read:
 * `no-sideways-features` forbids importing it, and that file documents the
 * same per-slice duplication for the same endpoint. `include_shared=true`, so
 * a credential shared INTO the project resolves too.
 */
import { collectCredentialTitles } from '@/entities/credential';
import type { CredentialTitleSource } from '@/entities/credential';
import { eliteaFetch } from '@/shared/api/generated/mutator';

/** A resolution check reads every row; it does not paginate (the baseline picker's own page size). */
const CREDENTIAL_PAGE_SIZE = 500;

interface ConfigurationPage {
  readonly items?: readonly CredentialTitleSource[];
  readonly shared?: { readonly items?: readonly CredentialTitleSource[] };
}

export function credentialTitlesQueryKey(projectId: string): readonly unknown[] {
  return ['chat-participants', 'configurations', 'titles', projectId];
}

export async function fetchCredentialTitles(projectId: string, signal?: AbortSignal): Promise<ReadonlySet<string>> {
  const search = new URLSearchParams({
    include_shared: 'true',
    shared_offset: '0',
    shared_limit: String(CREDENTIAL_PAGE_SIZE),
    limit: String(CREDENTIAL_PAGE_SIZE),
    offset: '0',
    section: 'credentials',
  });
  const envelope = await eliteaFetch<{ data: ConfigurationPage }>(
    `/configurations/configurations/${projectId}?${search.toString()}`,
    signal ? { signal } : {},
  );
  const page = envelope.data;
  return collectCredentialTitles([...(page.items ?? []), ...(page.shared?.items ?? [])]);
}
