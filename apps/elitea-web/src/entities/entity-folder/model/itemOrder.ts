import { sameId, type EntityId } from '@elitea/client-core/ids';
/** The entities displayed either side of a drop inside a folder; null at an end. */
export interface ItemNeighbours {
  readonly above: EntityId | null;
  readonly below: EntityId | null;
}

/**
 * The neighbours that put `entityId` at `toIndex` of the displayed order `ids`
 * (the index it has once it lands, as `arrayMove` counts it). The server turns
 * them into a position, so the client never does position arithmetic; "above"
 * is the larger position, since a folder's items sort DESCENDING. Undefined
 * when the entity is not displayed, the index is outside the list, or the drop
 * would leave it where it is.
 */
export function neighboursAt(ids: readonly EntityId[], entityId: EntityId, toIndex: number): ItemNeighbours | undefined {
  const from = ids.findIndex((id) => sameId(id, entityId));
  if (from === -1 || toIndex === from || toIndex < 0 || toIndex >= ids.length) return undefined;
  const rest = ids.filter((id) => !sameId(id, entityId));
  return { above: rest[toIndex - 1] ?? null, below: rest[toIndex] ?? null };
}

/**
 * The folder's `item_ids` with `entityId` moved between `above` and `below`,
 * the optimistic picture of a drop before the server answers. A neighbour the
 * list does not hold is ignored; with neither, the entity goes to the top.
 */
export function placeItem<T extends EntityId>(itemIds: readonly T[], entityId: EntityId, { above, below }: ItemNeighbours): T[] {
  const rest = itemIds.filter((id) => !sameId(id, entityId));
  const afterAbove = above === null ? -1 : rest.findIndex((id) => sameId(id, above));
  const beforeBelow = below === null ? -1 : rest.findIndex((id) => sameId(id, below));
  let at = 0;
  if (afterAbove !== -1) at = afterAbove + 1;
  else if (beforeBelow !== -1) at = beforeBelow;
  // The list says which form its ids have, and the entity is one of its ids.
  return [...rest.slice(0, at), entityId as T, ...rest.slice(at)];
}
