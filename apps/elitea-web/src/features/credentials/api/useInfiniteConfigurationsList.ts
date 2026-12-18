import { useInfiniteQuery } from '@tanstack/react-query';

import { getConfigurationsList } from './configurations';
import type { GetConfigurationsListParams } from './configurations';

/** Keep loaded pages in the query cache, within the configuration mutation invalidation scope. */
export function useInfiniteConfigurationsList(params: Omit<GetConfigurationsListParams, 'page' | 'sharedOffset'>) {
  const pageSize = params.pageSize ?? 20;
  const sharedLimit = params.sharedLimit ?? pageSize;
  return useInfiniteQuery({
    queryKey: ['credentials', 'configurations', 'infinite', params],
    initialPageParam: 0,
    queryFn: ({ pageParam, signal }) => getConfigurationsList({
      ...params,
      page: pageParam,
      sharedOffset: pageParam * sharedLimit,
    }, signal),
    getNextPageParam: (lastPage, _pages, lastPageParam) => {
      const nextPage = lastPageParam + 1;
      const hasOwn = nextPage * pageSize < lastPage.total;
      const hasShared = params.includeShared && nextPage * sharedLimit < (lastPage.shared?.total ?? 0);
      return hasOwn || hasShared ? nextPage : undefined;
    },
  });
}
