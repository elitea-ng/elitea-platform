import { useQuery } from '@tanstack/react-query';

import type { ToolkitInstance } from '@/shared/api/generated/model';
import { EliteaApiError, eliteaFetch } from '@/shared/api/generated/mutator';
import { getListToolkitInstancesQueryKey } from '@/shared/api/generated/toolkits/toolkits';

/**
 * The toolkit editor's detail read: `GET /elitea_core/tool/prompt_lib/{projectId}/{toolkitId}`
 * (`getToolkit` in v2.yaml), one row by id.
 *
 * It used to find the row inside the first page (100 rows) of the project's
 * toolkit list. A toolkit past that page, or one opened from a link whose tab
 * had another project selected, read as absent, and the editor redirected to
 * the list (issue 3390). The single read has no page to fall off.
 *
 * Called through `eliteaFetch` rather than the generated `getToolkit`: the
 * generated signature types the id as a number, while the route param is the
 * string the URL carries, and the server answers 404 for any id that is not
 * one of this project's toolkits (a non-numeric one included).
 *
 * The query key sits UNDER the list key (`getListToolkitInstancesQueryKey`), so
 * every place that refreshes the list after a write (save, tool selection,
 * create) refreshes this detail too, as it did when the detail was a list row.
 */
export interface UseToolkitDetailResult {
  readonly detail: ToolkitInstance | undefined;
  readonly isFetching: boolean;
  readonly isError: boolean;
  /**
   * True once the server has said this id is not a toolkit of this project
   * (404). `EditToolkit.tsx` returns to the list on it (elitea_issues #6081); a
   * read that failed for any other reason does not.
   */
  readonly isMissing: boolean;
}

function isNotFound(error: unknown): boolean {
  return error instanceof EliteaApiError && error.failure.kind === 'http' && error.failure.status === 404;
}

export function useToolkitDetail(projectId: string | undefined, toolkitId: string | undefined): UseToolkitDetailResult {
  const query = useQuery({
    queryKey: [...getListToolkitInstancesQueryKey(projectId ?? ''), 'detail', toolkitId],
    queryFn: async ({ signal }) => {
      const envelope = await eliteaFetch<{ data: ToolkitInstance }>(
        `/elitea_core/tool/prompt_lib/${projectId ?? ''}/${encodeURIComponent(toolkitId ?? '')}`,
        { signal },
      );
      return envelope.data;
    },
    // The app's query defaults never repeat a 4xx, so a missing toolkit redirects at once.
    enabled: projectId !== undefined && toolkitId !== undefined,
  });
  return {
    detail: query.data,
    isFetching: query.isFetching,
    isError: query.isError,
    isMissing: query.isError && isNotFound(query.error),
  };
}
