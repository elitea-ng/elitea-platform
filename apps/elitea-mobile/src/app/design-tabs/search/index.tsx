import { router, Stack, useLocalSearchParams } from 'expo-router';
import { useEffect, useMemo, useRef, useState } from 'react';
import type { SearchBarCommands } from 'react-native-screens';

import type { PublicAgent } from '@/api/queries/discover';
import type { SearchHit } from '@/db/search';
import { useDesign } from '@/design/DesignProvider';
import { buildSearchRows } from '@/features/chats/chatListModel';
import { SAMPLE_CHATS, SAMPLE_ORIGIN, SAMPLE_PROJECT_ID, SAMPLE_USER_NAME, sampleChatRow } from '@/features/designGallery/fixtures';
import { previewSearch } from '@/features/designGallery/searchPreviewDb';
import { SAMPLE_PUBLIC_AGENTS } from '@/features/designGallery/secondaryFixtures';
import { sampleAvatarOptions } from '@/features/home/HeaderAvatar';
import { SearchView } from '@/features/search/SearchView';
import { WorkspacePillView } from '@/features/workspaces/WorkspacePill';
import { log } from '@/lib/log';
import { bottomBarsClearance, searchBarOptions } from '@/ui';

/**
 * Development builds only: the Search tab with sample chats and agents (`/design-tabs/search`),
 * drawn by the real `SearchView` (D2). The chat half runs the real on-device full-text search
 * over a throwaway SQLCipher store (`searchPreviewDb`); the agents are matched by name here.
 * `?q=` types a query into the search field.
 */
export default function DesignSearchPreview() {
  const design = useDesign();
  const params = useLocalSearchParams<{ q?: string }>();
  const [query, setQuery] = useState(typeof params.q === 'string' ? params.q : '');
  const [now] = useState(() => Date.now());
  const [found, setFound] = useState<{ query: string; hits: SearchHit[] } | null>(null);
  const search = useRef<SearchBarCommands>(null);
  const loaded = useMemo(() => SAMPLE_CHATS.map((c) => sampleChatRow(c, now)).map((r) => ({ ...r, created_at: r.updated_at, duration: -1, message_groups_count: 1 })), [now]);
  const needle = query.trim();

  useEffect(() => {
    if (typeof params.q === 'string' && params.q !== '') {
      const timer = setTimeout(() => search.current?.setText(params.q as string), 400);
      return () => clearTimeout(timer);
    }
  }, [params.q]);
  useEffect(() => {
    if (needle === '') return;
    let live = true;
    previewSearch(needle, now)
      .then((result) => {
        if (live) setFound({ query: needle, hits: result.hits });
      })
      .catch((error: unknown) => log.warn('preview search failed', { error }));
    return () => {
      live = false;
    };
  }, [needle, now]);

  const hits = needle !== '' && found?.query === needle ? found.hits : null;
  const chats = needle === '' ? [] : buildSearchRows({ hits, loaded, query: needle, overlay: new Map(), now });
  const lower = needle.toLowerCase();
  const agents: PublicAgent[] = needle === '' ? [] : SAMPLE_PUBLIC_AGENTS.filter((a) => `${a.name} ${a.description}`.toLowerCase().includes(lower));
  return (
    <>
      <Stack.Screen
        options={{
          ...sampleAvatarOptions(SAMPLE_USER_NAME, () => router.push('/design-settings')),
          headerSearchBarOptions: { ...searchBarOptions(design, { placeholder: 'Search chats and agents', onChange: setQuery }).headerSearchBarOptions, ref: search },
        }}
      />
      <SearchView
        query={needle}
        chats={chats}
        agents={agents}
        agentStatus={needle === '' ? 'idle' : 'ready'}
        projectId={SAMPLE_PROJECT_ID}
        now={now}
        onOpenChat={() => {}}
        onOpenAgent={() => router.push('/design-secondary/agent')}
        onRetryAgents={() => {}}
        bottomInset={bottomBarsClearance()}
        header={<WorkspacePillView origin={SAMPLE_ORIGIN} image={null} />}
      />
    </>
  );
}
