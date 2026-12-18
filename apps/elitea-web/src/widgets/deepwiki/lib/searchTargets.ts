/**
 * What the palette's server searches read, and what a symbol row opens
 * (issue 3994 L3/L4).
 *
 * THE LATEST VERSION ONLY. The engine keeps ONE index per wiki, built by its
 * newest generation: section slugs and symbol line ranges are that
 * version's. Over an older version a section could land on a heading that
 * moved and a symbol on lines of another commit, so the server is not asked
 * there and the palette searches that version in the browser only. The
 * search still names the wiki the way the chat does (`chatPinsFor`).
 *
 * A SYMBOL OPENS ITS CODE. Today that is the code host at the wiki's commit,
 * the same link a citation chip builds (`sourceLinks.build`). The in-app code
 * peek (issue 3994 L1, #4070) is the better target once it lands; this
 * function is the one place that changes for it.
 */
import { chatPinsFor, sourceLinks, type ToolkitSettings, type WikiManifest } from '@/entities/wiki';
import type { WikiSymbolHit } from '@/features/wiki-search';

import type { ReaderActions } from '../model/readerActions';

/** The toolkit's own model under the platform's key, else the legacy prefixed one. */
function settingOf(settings: ToolkitSettings, key: string): unknown {
  return settings[key] ?? settings[`toolkit_configuration_${key}`];
}

/** A symbol at a known path: whether a link can be built at all for a manifest. */
const PROBE: WikiSymbolHit = { name: '', kind: '', marker: '', path: 'README.md', startLine: 1, endLine: 1, doc: '' };

/** The palette's server source; undefined when the wiki has no toolkit or no open version. */
export function remoteSearchSource(
  projectId: string,
  toolkitId: string | undefined,
  settings: ToolkitSettings | undefined,
  open: WikiManifest | undefined,
  version: { readonly key: string; readonly latest: boolean },
) {
  if (toolkitId === undefined || settings === undefined || open === undefined || !version.latest) return undefined;
  const model = settingOf(settings, 'llm_model');
  return {
    target: {
      projectId,
      toolkitId,
      llmModel: typeof model === 'string' ? model : '',
      embeddingModel: settingOf(settings, 'embedding_model'),
      repoIdentifierOverride: chatPinsFor(open).repoIdentifierOverride,
    },
    versionKey: version.key,
    // A symbol row must open something: none where no code link can be built.
    symbols: symbolLink(PROBE, open) !== null,
  };
}

/** The code-host link of a symbol at the wiki's commit; null where the commit or host is not known. */
export function symbolLink(hit: WikiSymbolHit, open: WikiManifest | undefined): string | null {
  return sourceLinks.build({
    repository: open?.repository,
    providerType: open?.provider_type,
    commitHash: open?.commit_hash,
    path: hit.path,
    startLine: hit.startLine,
    endLine: hit.endLine,
  });
}

/**
 * Opens a symbol the palette found: in the code peek, at the wiki's commit,
 * when the reader offers it (the owner's L4 decision, issue 3994), else its
 * code on the code host, in a new tab.
 */
export function openSymbol(hit: WikiSymbolHit, open: WikiManifest | undefined, peek?: ReaderActions['peek']): void {
  if (peek !== undefined && hit.path !== '') {
    peek({
      kind: 'file',
      source: 'code',
      path: hit.path,
      ...(hit.startLine === undefined ? {} : { startLine: hit.startLine }),
      ...(hit.endLine === undefined ? {} : { endLine: hit.endLine }),
    });
    return;
  }
  const href = symbolLink(hit, open);
  if (href !== null) window.open(href, '_blank', 'noopener,noreferrer');
}
