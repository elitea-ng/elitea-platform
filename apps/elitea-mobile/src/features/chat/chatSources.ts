import { WIKI_QUERY_TOOLKIT_TYPE, answerSourcesFromText } from '@elitea/client-core/wiki';

import type { ToolStep } from '@/features/chat/toolActivity';
import type { ObjectId } from '@/api/ids';

/**
 * The Sources row of an answer (#4016): what the answer's markers cite
 * (`<wiki_page: …>`, `<code_source: …>`, `<document_source: …>`, read by
 * client-core as web reads them, #4014) and the Inventory entities its
 * `inventory_search` calls cited. Each source says where a tap goes:
 *
 * - a wiki page opens in the app's wiki reader, when the answer queried
 *   exactly one wiki (a marker does not name its wiki: with none or several
 *   the chip is a label, never a link to the wrong wiki);
 * - an Inventory entity opens the graph in the web app (the app has no
 *   Inventory screen), searched for the entity's name;
 * - a code or document file links to its code host only when a commit pins
 *   it, which a chat answer never has: it is a label, as on web.
 */

export type SourceTarget =
  | { kind: 'wiki'; toolkitId: ObjectId; page: string; slug: string | null }
  | { kind: 'web'; url: string }
  | { kind: 'link'; url: string };

export interface ChatSource {
  id: string;
  kind: 'wiki' | 'code' | 'document' | 'entity';
  label: string;
  /** "Wiki page: router core", read by screen readers. */
  accessibilityLabel: string;
  /** Where a tap goes; null for a label. */
  target: SourceTarget | null;
}

export interface CitedEntity {
  toolkitId: string;
  name: string;
}

const KIND_WORD: Record<ChatSource['kind'], string> = { wiki: 'Wiki page', code: 'Code', document: 'Document', entity: 'Inventory entity' };

/** The one wiki toolkit the reply's `wikis_query` calls answered from, or null (none, or several). */
export function wikiToolkitOf(steps: readonly ToolStep[]): number | null {
  const ids = new Set(steps.filter((step) => step.toolkitType === WIKI_QUERY_TOOLKIT_TYPE && step.toolkitId !== undefined).map((step) => step.toolkitId));
  if (ids.size !== 1) return null;
  const id = Number([...ids][0]);
  return Number.isSafeInteger(id) && id > 0 ? id : null;
}

/** The entities the reply's live `inventory_search` calls cited (a stored answer reads them with `useCitedEntities`). */
export function liveCitedEntities(steps: readonly ToolStep[]): CitedEntity[] {
  return steps.flatMap((step) => (step.toolkitId === undefined ? [] : (step.citedEntities ?? []).map((name) => ({ toolkitId: step.toolkitId as string, name }))));
}

/**
 * The web app's Inventory workspace for one graph, on its Entities tab searched for an entity
 * (`/inventory/{toolkit}?tab=entities&q=`): without `tab` the workspace opens Graph or Sources,
 * where `q` searches nothing.
 */
export function inventoryEntityUrl(origin: string, toolkitId: string, name: string): string {
  return `${origin}/inventory/${encodeURIComponent(toolkitId)}?tab=entities&q=${encodeURIComponent(name)}`;
}

export function chatSources(
  text: string,
  steps: readonly ToolStep[],
  entities: readonly CitedEntity[],
  origin: string | null,
): ChatSource[] {
  const toolkitId = wikiToolkitOf(steps);
  const sources: ChatSource[] = answerSourcesFromText(text, { toolkitId }).map((source) => {
    const accessibilityLabel = `${KIND_WORD[source.kind]}: ${source.label}`;
    if (source.kind === 'wiki') {
      return {
        id: source.id,
        kind: 'wiki',
        label: source.label,
        accessibilityLabel,
        target: toolkitId === null ? null : { kind: 'wiki', toolkitId, page: source.page, slug: source.slug ?? null },
      };
    }
    return { id: source.id, kind: source.kind, label: source.label, accessibilityLabel, target: source.href === undefined ? null : { kind: 'link', url: source.href } };
  });
  const seen = new Set<string>();
  for (const entity of entities) {
    const id = `entity:${entity.toolkitId}:${entity.name}`;
    if (seen.has(id)) continue;
    seen.add(id);
    sources.push({
      id,
      kind: 'entity',
      label: entity.name,
      accessibilityLabel: `${KIND_WORD.entity}: ${entity.name}`,
      target: origin === null ? null : { kind: 'web', url: inventoryEntityUrl(origin, entity.toolkitId, entity.name) },
    });
  }
  return sources;
}
