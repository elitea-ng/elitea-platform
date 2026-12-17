import { router, Stack, useLocalSearchParams, type Href } from 'expo-router';
import * as WebBrowser from 'expo-web-browser';
import { useCallback } from 'react';

import { useWikiPage } from '@/api/queries/wikis';
import { WikiPageView, type PageState } from '@/features/wiki/WikiViews';
import { pageOf, wikiWebUrl } from '@/features/wiki/wikiRoutes';
import { useWikiReader } from '@/features/wiki/useWikiReader';
import { useSession } from '@/state/session';

/**
 * One wiki page (#3994 L9), opened from the tree or from a chat answer's wiki
 * chip (#4016): `page` is the tree's page id (`architecture/router`), or a
 * manifest key; `version` the version read (the newest when absent or gone).
 */
export default function WikiPageScreen() {
  const params = useLocalSearchParams<{ toolkitId: string; page?: string; version?: string; slug?: string }>();
  const toolkitId = /^\d{1,15}$/.test(params.toolkitId ?? '') ? Number(params.toolkitId) : null;
  const projectId = useSession((s) => s.projectId);
  const origin = useSession((s) => s.serverOrigin);
  const reader = useWikiReader(projectId, toolkitId, params.version ?? null);
  const { page, previous, next } = pageOf(reader.tree, params.page ?? null);
  const wikiId = reader.open?.wiki_id ?? '';
  const body = useWikiPage(projectId, wikiId, page?.key ?? '', page !== null && !page.failed && reader.status.kind === 'ready');
  const failedEntry = page?.failed === true ? (reader.open?.pages ?? []).find((entry) => typeof entry !== 'string' && entry.key === page.key) : undefined;
  const state: PageState =
    reader.status.kind !== 'ready'
      ? reader.status.kind === 'loading'
        ? { kind: 'loading' }
        : { kind: 'error' }
      : page === null
        ? { kind: 'missing' }
        : page.failed
          ? { kind: 'failed', error: typeof failedEntry === 'object' ? (failedEntry.error ?? null) : null }
          : body.isPending
            ? { kind: 'loading' }
            : body.error || body.data === undefined
              ? { kind: 'error' }
              : body.data.text === null
                ? { kind: 'unreadable' }
                : { kind: 'text', text: body.data.text };
  const open = useCallback(
    (target: string, slug: string | null) =>
      router.push({
        pathname: '/wiki/[toolkitId]/page',
        params: { toolkitId: String(toolkitId), page: target, ...(reader.openId === null ? {} : { version: reader.openId }), ...(slug === null ? {} : { slug }) },
      } as Href),
    [toolkitId, reader.openId],
  );
  const webUrl = origin !== null && toolkitId !== null && page !== null ? wikiWebUrl(origin, toolkitId, page.id) : null;
  const title = page === null ? 'Page' : page.overview ? 'Overview' : page.title;
  return (
    <>
      <Stack.Screen options={{ title }} />
      <WikiPageView
        state={state}
        title={title}
        source={{ repository: reader.open?.repository, provider_type: reader.open?.provider_type, commit_hash: reader.open?.commit_hash }}
        onOpenPage={open}
        onOpenWeb={webUrl === null ? null : () => void WebBrowser.openBrowserAsync(webUrl).catch(() => {})}
        previous={previous}
        next={next}
        onNavigate={(target) => open(target.id, null)}
        onRetry={() => void (reader.status.kind === 'ready' ? body.refetch() : reader.query.refetch())}
        slug={params.slug ?? null}
        onOpenTree={() => router.navigate({ pathname: '/wiki/[toolkitId]', params: { toolkitId: String(toolkitId) } } as Href)}
      />
    </>
  );
}
