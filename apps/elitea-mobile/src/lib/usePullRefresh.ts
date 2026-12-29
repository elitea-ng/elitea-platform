import { useCallback, useEffect, useRef, useState } from 'react';

/**
 * The pull-to-refresh spinner, shown only for a refresh the person pulled. A list also reads
 * again on its own (coming back to the app, a sync): with the spinner for those, iOS moves the
 * list under a large title by itself, and the title stays on top of the search field until the
 * list is scrolled.
 */
export function usePullRefresh(refetch: () => Promise<unknown>): { refreshing: boolean; onRefresh: () => void } {
  const [refreshing, setRefreshing] = useState(false);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  const onRefresh = useCallback(() => {
    const done = () => {
      if (mounted.current) setRefreshing(false);
    };
    setRefreshing(true);
    refetch().then(done, done);
  }, [refetch]);
  return { refreshing, onRefresh };
}
