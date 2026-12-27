/**
 * The pickers of the governed agent forms (issue 4133): projects, the agents
 * and versions of one project, and the toolkits of one project, by name.
 * Every read is one bounded page (at most `CHOICE_PAGE_SIZE` rows) with a
 * search text, and a row is an id, a name and one short word. No setting and
 * no credential reaches the console through them.
 *
 * Projects, agents and versions come from `GET /console/agent_identities/choices`
 * (any read permission of the identity and mandate pages); toolkits from
 * `GET /projects/{id}/credential_grants/toolkits` (the grant page's own
 * permission, resolved in that project). The server decides every call.
 */
import { useInfiniteQuery } from '@tanstack/react-query';

import { listCredentialGrantToolkits, listGovernanceChoices } from '@/shared/api/generated/admin/admin';
import { unwrapBody } from '@/shared/api/unwrap';

/** Rows per page: the server's bound. */
const CHOICE_PAGE_SIZE = 25;

/** What a picker lists. A source that is not complete (no project yet) lists nothing. */
export type ChoiceSource =
  | { readonly kind: 'project' }
  | { readonly kind: 'agent'; readonly projectId: string | undefined }
  | { readonly kind: 'version'; readonly projectId: string | undefined; readonly applicationId: string | undefined }
  | { readonly kind: 'toolkit'; readonly projectId: string | undefined };

export interface GovernanceChoice {
  readonly id: string;
  readonly name: string;
  /** One short word: the status of a version, the type of a toolkit. */
  readonly detail?: string;
}

interface Page {
  readonly rows: readonly GovernanceChoice[];
  readonly has_more: boolean;
}

/** Whether the source names everything its read needs. */
export function sourceIsReady(source: ChoiceSource): boolean {
  switch (source.kind) {
    case 'project':
      return true;
    case 'agent':
    case 'toolkit':
      return source.projectId !== undefined;
    case 'version':
      return source.projectId !== undefined && source.applicationId !== undefined;
  }
}

function readPage(response: unknown, context: string): Page {
  const value = unwrapBody(response);
  if (typeof value !== 'object' || value === null || !Array.isArray((value as { rows?: unknown }).rows)) {
    throw new Error(`${context}: the server answered with an unrecognised body`);
  }
  const { rows, has_more } = value as { rows: GovernanceChoice[]; has_more?: unknown };
  return { rows, has_more: has_more === true };
}

async function fetchPage(source: ChoiceSource, q: string, offset: number): Promise<Page> {
  const paging = { ...(q === '' ? {} : { q }), limit: CHOICE_PAGE_SIZE, offset };
  switch (source.kind) {
    case 'project':
      return readPage(await listGovernanceChoices({ kind: 'project', ...paging }), 'listGovernanceChoices');
    case 'agent':
      return readPage(await listGovernanceChoices({ kind: 'agent', project_id: source.projectId, ...paging }), 'listGovernanceChoices');
    case 'version':
      return readPage(
        await listGovernanceChoices({ kind: 'version', project_id: source.projectId, application_id: source.applicationId, ...paging }),
        'listGovernanceChoices',
      );
    case 'toolkit':
      return readPage(await listCredentialGrantToolkits(source.projectId ?? '', paging), 'listCredentialGrantToolkits');
  }
}

export interface GovernanceChoices {
  readonly rows: readonly GovernanceChoice[];
  readonly hasMore: boolean;
  readonly loading: boolean;
  readonly loadingMore: boolean;
  readonly failed: boolean;
  readonly loadMore: () => void;
}

/** The pages of one source and one search text, one more on `loadMore`. */
export function useGovernanceChoices(source: ChoiceSource, q: string, enabled = true): GovernanceChoices {
  const ready = enabled && sourceIsReady(source);
  const query = useInfiniteQuery({
    queryKey: ['admin', 'governance-choices', source, q],
    enabled: ready,
    initialPageParam: 0,
    queryFn: ({ pageParam }) => fetchPage(source, q, pageParam),
    getNextPageParam: (last, pages) => (last.has_more ? pages.length * CHOICE_PAGE_SIZE : undefined),
  });
  return {
    rows: ready ? (query.data?.pages.flatMap((page) => page.rows) ?? []) : [],
    hasMore: ready && query.hasNextPage,
    loading: ready && query.isLoading,
    loadingMore: query.isFetchingNextPage,
    failed: ready && query.isError,
    loadMore: () => {
      void query.fetchNextPage();
    },
  };
}
