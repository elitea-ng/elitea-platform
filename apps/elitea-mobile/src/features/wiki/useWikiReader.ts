import { useMemo } from 'react';
import { buildWikiTree, openVersion, versionId, versionOptions, type WikiManifest, type WikiTree } from '@elitea/client-core/wiki';

import { useWiki } from '@/api/queries/wikis';
import type { ViewStatus } from '@/features/wiki/WikiViews';
import { useOnline } from '@/lib/network';
import type { ObjectId } from '@/api/ids';

/**
 * One wiki as the reader shows it (#3994 L9): its versions newest first, the
 * open one (the chosen version while the listing holds it, else the newest:
 * `openVersion`, as on web) and that version's page tree. The tree reads the
 * manifest: a version-3 manifest names each page's title, section and order
 * and marks a failed page; a version-2 one lists keys, titled from their file
 * names, with an empty object read as a failed page.
 */
export function useWikiReader(projectId: ObjectId | null, toolkitId: ObjectId | null, chosenVersion: string | null) {
  const online = useOnline();
  const query = useWiki(projectId, toolkitId, online);
  const data = query.data ?? null;
  const versions = useMemo(() => versionOptions(data?.versions ?? []), [data?.versions]);
  const open: WikiManifest | undefined = openVersion(data?.versions, chosenVersion);
  const sizes = useMemo(() => new Map((data?.objects ?? []).map((object) => [object.key, object.size_bytes])), [data?.objects]);
  const tree: WikiTree = useMemo(
    () => buildWikiTree({ wikiId: open?.wiki_id ?? '', pages: open?.pages ?? [], sizes, structure: null }),
    [open?.wiki_id, open?.pages, sizes],
  );
  const status: ViewStatus = !online
    ? { kind: 'error', message: 'Wikis are read online. Connect and try again.' }
    : query.isPending
      ? { kind: 'loading' }
      : query.error
        ? { kind: 'error', message: 'The workspace did not answer. Try again.' }
        : data === null
          ? { kind: 'error', message: 'This wiki is gone, or you cannot open it.' }
          : { kind: 'ready' };
  return { query, data, versions, open, openId: open === undefined ? null : versionId(open), tree, status };
}
