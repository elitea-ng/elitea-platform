import { router, Stack, useLocalSearchParams, type Href } from 'expo-router';
import { useState } from 'react';
import { RefreshControl } from 'react-native';

import { useDesign } from '@/design/DesignProvider';
import { WikiTreeView } from '@/features/wiki/WikiViews';
import { useWikiReader } from '@/features/wiki/useWikiReader';
import { useSession } from '@/state/session';

/** One wiki (#3994 L9): its version picker and page tree. A tap opens the page in this version. */
export default function WikiScreen() {
  const { colors } = useDesign();
  const params = useLocalSearchParams<{ toolkitId: string }>();
  const toolkitId = /^\d{1,15}$/.test(params.toolkitId ?? '') ? Number(params.toolkitId) : null;
  const projectId = useSession((s) => s.projectId);
  const [chosen, setChosen] = useState<string | null>(null);
  const reader = useWikiReader(projectId, toolkitId, chosen);
  const title = reader.data?.toolkit.name ?? 'Wiki';
  return (
    <>
      <Stack.Screen options={{ title }} />
      <WikiTreeView
        status={reader.status}
        title={title}
        versions={reader.versions}
        selectedVersion={reader.openId}
        onSelectVersion={setChosen}
        tree={reader.tree}
        otherWikis={reader.data?.otherWikis ?? false}
        onOpenPage={(page) =>
          router.push({
            pathname: '/wiki/[toolkitId]/page',
            params: { toolkitId: String(toolkitId), page: page.id, ...(reader.openId === null ? {} : { version: reader.openId }) },
          } as Href)
        }
        onRetry={() => void reader.query.refetch()}
        refreshControl={<RefreshControl refreshing={reader.query.isRefetching} onRefresh={() => void reader.query.refetch()} tintColor={colors.accent} />}
      />
    </>
  );
}
