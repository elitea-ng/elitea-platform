/**
 * "Every saved credential title this project answers to", for the chat
 * participants panel's toolkit credential warning (#4029).
 *
 * Local copy of `features/agents/api/useProjectCredentialTitles.ts`'s read:
 * `no-sideways-features` forbids importing it, and that file documents the
 * same per-slice duplication for the same endpoint. `include_shared=true`, so
 * a credential shared INTO the project resolves too.
 *
 * Every page is read: a title missing from the set is read as a DELETED
 * credential, so a set cut at one page would mark a healthy toolkit as broken.
 * A project with more pages than the cap answers no verdict (`undefined`).
 */
import { collectCredentialTitles } from '@/entities/credential';
import type { CredentialTitleSource } from '@/entities/credential';
import { eliteaFetch } from '@/shared/api/generated/mutator';

const CREDENTIAL_PAGE_SIZE = 500;
/** 20 pages of 500: past it the read gives no verdict rather than a partial one. */
const MAX_CREDENTIAL_PAGES = 20;

interface ConfigurationPage {
  readonly items?: readonly CredentialTitleSource[];
  readonly total?: number;
  readonly shared?: { readonly items?: readonly CredentialTitleSource[]; readonly total?: number };
}

/**
 * `titles` are the credential titles the project's toolkits name, so a
 * toolkit saved with another credential is checked against a fresh read
 * rather than a list cached before that credential existed.
 */
export function credentialTitlesQueryKey(projectId: string, titles: readonly string[]): readonly unknown[] {
  return ['chat-participants', 'configurations', 'titles', projectId, titles];
}

async function fetchPage(projectId: string, offset: number, sharedOffset: number, signal?: AbortSignal): Promise<ConfigurationPage> {
  const search = new URLSearchParams({
    include_shared: 'true',
    shared_offset: String(sharedOffset),
    shared_limit: String(CREDENTIAL_PAGE_SIZE),
    limit: String(CREDENTIAL_PAGE_SIZE),
    offset: String(offset),
    section: 'credentials',
  });
  const envelope = await eliteaFetch<{ data: ConfigurationPage }>(
    `/configurations/configurations/${projectId}?${search.toString()}`,
    signal ? { signal } : {},
  );
  return envelope.data;
}

/** More rows remain when the server's total is above what was read, or (no total) when the page came back full. */
function hasMore(read: number, pageLength: number, total: number | undefined): boolean {
  if (typeof total === 'number') return read < total && pageLength > 0;
  return pageLength >= CREDENTIAL_PAGE_SIZE;
}

interface PagedRead {
  readonly own: readonly CredentialTitleSource[];
  readonly shared: readonly CredentialTitleSource[];
  readonly ownMore: boolean;
  readonly sharedMore: boolean;
}

function nextRead(read: PagedRead, result: ConfigurationPage): PagedRead {
  const ownItems = read.ownMore ? (result.items ?? []) : [];
  const sharedItems = read.sharedMore ? (result.shared?.items ?? []) : [];
  const own = [...read.own, ...ownItems];
  const shared = [...read.shared, ...sharedItems];
  return {
    own,
    shared,
    ownMore: read.ownMore && hasMore(own.length, ownItems.length, result.total),
    sharedMore: read.sharedMore && hasMore(shared.length, sharedItems.length, result.shared?.total),
  };
}

/** Pages are read one after another: each asks from where the last one ended. */
async function readPages(projectId: string, read: PagedRead, pagesLeft: number, signal?: AbortSignal): Promise<PagedRead> {
  if (pagesLeft === 0 || !(read.ownMore || read.sharedMore)) return read;
  const result = await fetchPage(projectId, read.own.length, read.shared.length, signal);
  return readPages(projectId, nextRead(read, result), pagesLeft - 1, signal);
}

export async function fetchCredentialTitles(projectId: string, signal?: AbortSignal): Promise<ReadonlySet<string> | null> {
  const read = await readPages(projectId, { own: [], shared: [], ownMore: true, sharedMore: true }, MAX_CREDENTIAL_PAGES, signal);
  // Still more after the cap: no verdict, never a partial one.
  if (read.ownMore || read.sharedMore) return null;
  return collectCredentialTitles([...read.own, ...read.shared]);
}
