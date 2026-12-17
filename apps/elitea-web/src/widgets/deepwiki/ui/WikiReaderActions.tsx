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
import { useMemo, useState } from 'react';

import { getArtifactSource, type ToolkitSettings, type WikiManifest } from '@/entities/wiki';

import type { WikiCitation } from '../lib/citationMarkup';
import type { GenerationRun } from '../model/useGenerationRun';
import { ReaderActionsContext, type ReaderActions } from '../model/readerActions';
import { CodePeekPanel } from './CodePeekPanel';

type FileCitation = Extract<WikiCitation, { kind: 'file' }>;

export interface WikiReaderActionsProps {
  readonly projectId: string;
  readonly settings: ToolkitSettings | undefined;
  readonly wiki: WikiManifest | undefined;
  /** The open version is the wiki's newest. */
  readonly newest: boolean;
  readonly run: Pick<GenerationRun, 'running' | 'regeneratePage'>;
  readonly children: React.ReactNode;
}

/** The actions the open wiki and toolkit allow. */
export function readerActionsFor(
  input: Omit<WikiReaderActionsProps, 'children' | 'projectId'>,
  openPeek: (citation: FileCitation) => void,
): ReaderActions {
  const { settings, wiki, newest, run } = input;
  const repository = settings !== undefined && getArtifactSource(settings) === null;
  const version = wiki?.wiki_version_id ?? '';
  return {
    peek: repository
      ? (citation) => {
          if (citation.kind === 'file' && citation.path !== '') openPeek(citation);
        }
      : undefined,
    regenerate:
      settings !== undefined && newest && version !== '' && !run.running
        ? (pageKey) => {
            void run.regeneratePage(pageKey, version);
          }
        : undefined,
  };
}

export function WikiReaderActions({
  projectId,
  settings,
  wiki,
  newest,
  run,
  children,
}: WikiReaderActionsProps): React.JSX.Element {
  const [citation, setCitation] = useState<FileCitation | null>(null);
  const { running, regeneratePage } = run;
  const actions = useMemo(
    () => readerActionsFor({ settings, wiki, newest, run: { running, regeneratePage } }, setCitation),
    [settings, wiki, newest, running, regeneratePage],
  );
  return (
    <ReaderActionsContext.Provider value={actions}>
      {children}
      {settings === undefined || wiki === undefined ? null : (
        <CodePeekPanel
          projectId={Number(projectId)}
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
