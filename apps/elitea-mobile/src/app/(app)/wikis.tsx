import { router, type Href } from 'expo-router';
import { RefreshControl } from 'react-native';

import { useWikiToolkits } from '@/api/queries/wikis';
import { useDesign } from '@/design/DesignProvider';
import { WikiListView } from '@/features/wiki/WikiViews';
import { useOnline } from '@/lib/network';
import { useSession } from '@/state/session';

/** Settings → Wikis (#3994 L9): the selected project's DeepWikis, read only. Online only. */
export default function WikisScreen() {
  const { colors } = useDesign();
  const projectId = useSession((s) => s.projectId);
  const online = useOnline();
  const wikis = useWikiToolkits(projectId, online);
  const status = !online
    ? { kind: 'error' as const, message: 'Wikis are read online. Connect and try again.' }
    : wikis.isPending
      ? { kind: 'loading' as const }
      : wikis.error
        ? { kind: 'error' as const, message: 'The workspace did not answer. Try again.' }
        : { kind: 'ready' as const };
  return (
    <WikiListView
      status={status}
      wikis={wikis.data ?? []}
      onOpen={(wiki) => router.push({ pathname: '/wiki/[toolkitId]', params: { toolkitId: String(wiki.id) } } as Href)}
      onRetry={() => void wikis.refetch()}
      refreshControl={<RefreshControl refreshing={wikis.isRefetching} onRefresh={() => void wikis.refetch()} tintColor={colors.accent} />}
    />
  );
}
