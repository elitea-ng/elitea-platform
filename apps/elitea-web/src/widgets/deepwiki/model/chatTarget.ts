/**
 * What the wiki chat asks: the toolkit, its settings, and the open version's
 * pins. Shared by the docked chat and the full-height chat page (issue 3990),
 * so both ask about the version the reader has open.
 */
import { chatPinsFor, type ToolkitSettings, type WikiManifest } from '@/entities/wiki';

import type { WikiTree } from '@/features/wiki-browser';

import type { WikiChatTarget } from '../api/wikiChatApi';
import { wireId } from '@elitea/client-core/ids';

/** The provider's toolkit name — the SPI addresses it lowercased. */
const WIKI_TOOLKIT_NAME = 'wikis';

/**
 * The chat is pinned to the OPEN wiki's own identifiers (`chatPinsFor`), never
 * to the toolkit's repository name: the override is a cache key, and a bare
 * repository name is a key nothing was indexed under.
 */
export function chatTargetFor(
  projectId: string,
  toolkitId: string | undefined,
  settings: ToolkitSettings | undefined,
  open: WikiManifest | undefined,
): WikiChatTarget | null {
  if (toolkitId === undefined || settings === undefined) return null;
  return {
    projectId: wireId(projectId),
    toolkitId: wireId(toolkitId),
    toolkitName: WIKI_TOOLKIT_NAME,
    toolkitType: WIKI_TOOLKIT_NAME,
    settings,
    ...chatPinsFor(open),
    // The VERSION pin for an attachment: the open manifest's own id, so a
    // page attached to a question resolves against the version being read.
    ...(open?.wiki_version_id ? { wikiVersionId: open.wiki_version_id } : {}),
  };
}

/**
 * The pages a question can attach, titled as the tree shows them. A FAILED
 * page is left out (#3985): its object is empty, so attaching it would ground
 * an answer in a page it never saw.
 */
export function attachablePages(tree: WikiTree): readonly { readonly id: string; readonly title: string }[] {
  return tree.order.filter((page) => !page.failed).map((page) => ({ id: page.key, title: page.title }));
}
