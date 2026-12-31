import { RefreshControl, type RefreshControlProps } from 'react-native';

import { useDesign } from '@/design/DesignProvider';
import { usePullRefresh } from '@/lib/usePullRefresh';

/** A list's `refreshControl`: it spins only for a refresh the person pulled (`usePullRefresh`). */
export function PullRefresh({ refetch, ...rest }: { refetch: () => Promise<unknown> } & Omit<RefreshControlProps, 'refreshing' | 'onRefresh' | 'tintColor'>) {
  const { colors } = useDesign();
  // `rest` is what the scroll view adds (on Android its style and children).
  return <RefreshControl {...rest} {...usePullRefresh(refetch)} tintColor={colors.accent} />;
}
