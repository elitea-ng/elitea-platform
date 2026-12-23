import { useInfiniteQuery } from '@tanstack/react-query';

import { getConfigurationsList } from './configurations';
import type { GetConfigurationsListParams } from './configurations';

/**
 * The configurations list as pages that ADD UP: "Load more" appends the next
 * page under the ones already shown (#3778). The plain `useConfigurationsList`
 * answers one page per call, so a page index that grows replaces the list.
 *
 * Own rows page by `offset = page * pageSize`; shared-in rows page by their own
 * `shared_offset`, which has to move with the page too, or every page would
 * repeat the first page of shared rows. The key sits under the credentials root,
 * so a save or a delete refetches every loaded page.
 */
export function useInfiniteConfigurationsList(params: Omit<GetConfigurationsListParams, 'page' | 'sharedOffset'>) {
  const pageSize = params.pageSize ?? 20;
  const sharedLimit = params.sharedLimit ?? pageSize;
  return useInfiniteQuery({
    queryKey: ['credentials', 'configurations', 'infinite', params],
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) =>
      getConfigurationsList({ ...params, page: pageParam, sharedOffset: pageParam * sharedLimit }, signal),
    getNextPageParam: (lastPage, _pages, lastPageParam) => {
      const next = lastPageParam + 1;
      const moreOwn = next * pageSize < lastPage.total;
      const moreShared = params.includeShared === true && next * sharedLimit < (lastPage.shared?.total ?? 0);
      return moreOwn || moreShared ? next : undefined;
    },
  });
}
