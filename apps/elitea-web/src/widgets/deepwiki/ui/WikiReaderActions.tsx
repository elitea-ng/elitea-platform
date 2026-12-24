/**
 * The reader's actions beyond reading (issue 3994), provided once for the
 * workspace: the code peek (L1) and "Regenerate this page" (L7).
 *
 * - THE PEEK is offered for a repository source only: an artifact folder has
 *   no code host and no commit to read a file at.
 * - REGENERATE is offered on the NEWEST version only (a page written into an
 *   older version would mix two runs), and not while a run is going: the
 *   progress card holds one run at a time.
 */
import { useEffect, useMemo, useState } from 'react';

import { getArtifactSource, type ToolkitSettings, type WikiManifest } from '@/entities/wiki';
import { t } from '@/shared/i18n';

import type { WikiCitation } from '../lib/citationMarkup';
import type { GenerationRun } from '../model/useGenerationRun';
import { ReaderActionsContext, type PeekBridge, type ReaderActions } from '../model/readerActions';
import { CodePeekPanel } from './CodePeekPanel';
import { wireId } from '@elitea/client-core/ids';

type FileCitation = Extract<WikiCitation, { kind: 'file' }>;

export interface WikiReaderActionsProps {
  readonly projectId: string;
  readonly settings: ToolkitSettings | undefined;
  readonly wiki: WikiManifest | undefined;
  /** The wiki's versions, newest first: only the newest can regenerate a page. */
  readonly versions: readonly { readonly wiki: WikiManifest }[];
  readonly run: Pick<GenerationRun, 'running' | 'regeneratePage'>;
  /** Kept pointing at the peek, for the search palette's symbols (issue 3994 L4). */
  readonly bridge?: PeekBridge | undefined;
  readonly children: React.ReactNode;
}

interface ActionsInput {
  readonly settings: ToolkitSettings | undefined;
  readonly wiki: WikiManifest | undefined;
  /** The open version is the wiki's newest. */
  readonly newest: boolean;
  readonly run: WikiReaderActionsProps['run'];
}

/** The actions the open wiki and toolkit allow. */
export function readerActionsFor(
  input: ActionsInput,
  openPeek: (citation: FileCitation) => void,
): ReaderActions {
  const { settings, wiki, newest, run } = input;
  const repository = settings !== undefined && getArtifactSource(settings) === null;
  const version = wiki?.wiki_version_id ?? '';
  const peek: ReaderActions['peek'] = repository
    ? (citation) => {
        if (citation.kind === 'file' && citation.path !== '') openPeek(citation);
      }
    : undefined;
  if (settings === undefined || !newest || version === '' || run.running) return { peek };
  const unavailable = regenerateRefusal(repository, wiki);
  if (unavailable !== null) return { peek, regenerateUnavailable: unavailable };
  return {
    peek,
    regenerate: (pageKey) => {
      void run.regeneratePage(pageKey, version);
    },
  };
}

/** Why the open version cannot regenerate one page, or null when it can. */
function regenerateRefusal(repository: boolean, wiki: WikiManifest | undefined): string | null {
  if (!repository) {
    return t('deepwiki.regenerate.folder', 'A wiki generated from an artifact folder cannot regenerate one page.');
  }
  if (!wiki?.plan_key) {
    return t(
      'deepwiki.regenerate.noPlan',
      'This version was generated before pages could be regenerated. Generate the wiki again to regenerate its pages.',
    );
  }
  return null;
}

export function WikiReaderActions({
  projectId,
  settings,
  wiki,
  versions,
  run,
  bridge,
  children,
}: WikiReaderActionsProps): React.JSX.Element {
  const [citation, setCitation] = useState<FileCitation | null>(null);
  const newest = wiki !== undefined && versions[0]?.wiki.wiki_version_id === wiki.wiki_version_id;
  const { running, regeneratePage } = run;
  const actions = useMemo(
    () => readerActionsFor({ settings, wiki, newest, run: { running, regeneratePage } }, setCitation),
    [settings, wiki, newest, running, regeneratePage],
  );
  useEffect(() => {
    if (bridge === undefined) return undefined;
    bridge.current = actions.peek;
    return () => {
      bridge.current = undefined;
    };
  }, [bridge, actions.peek]);
  return (
    <ReaderActionsContext.Provider value={actions}>
      {children}
      {settings === undefined || wiki === undefined ? null : (
        <CodePeekPanel
          projectId={wireId(projectId)}
          settings={settings}
          wiki={wiki}
          citation={citation}
          onClose={() => {
            setCitation(null);
          }}
        />
      )}
    </ReaderActionsContext.Provider>
  );
}
