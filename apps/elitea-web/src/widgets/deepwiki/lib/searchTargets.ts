/**
 * What the palette's server searches read, and what a symbol row opens
 * (issue 3994 L3/L4).
 *
 * THE OPEN VERSION'S PIN. A server search names the wiki the way the chat
 * does (`chatPinsFor`): the open manifest's canonical identifier, so the
 * index searched is the version being read where the engine holds it.
 *
 * A SYMBOL OPENS ITS CODE. Today that is the code host at the wiki's commit,
 * the same link a citation chip builds (`sourceLinks.build`). The in-app code
 * peek (issue 3994 L1, #4070) is the better target once it lands; this
 * function is the one place that changes for it.
 */
import { chatPinsFor, sourceLinks, type ToolkitSettings, type WikiManifest } from '@/entities/wiki';
import type { WikiSymbolHit } from '@/features/wiki-search';

/** The toolkit's own model under the platform's key, else the legacy prefixed one. */
function settingOf(settings: ToolkitSettings, key: string): unknown {
  return settings[key] ?? settings[`toolkit_configuration_${key}`];
}

/** The palette's server source; undefined when the wiki has no toolkit or no open version. */
export function remoteSearchSource(
  projectId: string,
  toolkitId: string | undefined,
  settings: ToolkitSettings | undefined,
  open: WikiManifest | undefined,
  versionKey: string,
) {
  if (toolkitId === undefined || settings === undefined || open === undefined) return undefined;
  const model = settingOf(settings, 'llm_model');
  return {
    target: {
      projectId,
      toolkitId,
      llmModel: typeof model === 'string' ? model : '',
      embeddingModel: settingOf(settings, 'embedding_model'),
      repoIdentifierOverride: chatPinsFor(open).repoIdentifierOverride,
    },
    versionKey,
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

/** Opens a symbol the palette found: its code on the code host, in a new tab. */
export function openSymbol(hit: WikiSymbolHit, open: WikiManifest | undefined): void {
  const href = symbolLink(hit, open);
  if (href !== null) window.open(href, '_blank', 'noopener,noreferrer');
}
