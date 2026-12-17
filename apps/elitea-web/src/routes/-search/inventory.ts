/**
 * The Inventory workspace's URL keys (#3971, #3972), shared by its two
 * routes (`/inventory` with one toolkit, and `/inventory/$toolkitId`): the
 * tab, the search, the list's facets, sort, page and page size, the open
 * entity, and the graph's seed, depth and limit. A reload or a shared link
 * restores the view. Each key's schema is the registry's (`./params.ts`).
 */
import { pickParams } from './params';

export const INVENTORY_SEARCH = pickParams(
  'tab',
  'q',
  'type',
  'layer',
  'source',
  'sort',
  'page',
  'size',
  'entity',
  'seed',
  'depth',
  'limit',
);
