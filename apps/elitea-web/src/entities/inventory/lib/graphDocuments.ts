/**
 * Reading the paged lists and the bounded subgraphs (#3970) the Inventory
 * workspace draws.
 *
 * APART FROM `toolDocuments.ts` because these shapes are newer and read
 * together: a page of a list, a neighbourhood for the canvas, and the
 * entities an answer cited. The list tools report `total`, `offset`,
 * `limit` and `revision` beside their rows; `get_subgraph` answers `nodes`
 * and `edges`; `get_entities_by_ids` answers `results` of `{entity, score}`
 * and `edges`. One reader serves both graph shapes, so the canvas does not
 * learn which tool filled it.
 *
 * A COUNT THE ENGINE DID NOT REPORT IS NULL, NOT 0. A list from an older
 * engine has no `total`; "1–50 of 0" would be a lie the pager tells.
 */
import type { InventoryEdge, InventoryPageInfo, InventorySubgraph } from '../model/types';
import { readEntity } from './toolDocuments';

type Doc = Record<string, unknown> | undefined;

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function count(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

function text(value: unknown): string {
  return typeof value === 'string' ? value : '';
}

/** The paging keys a JSON listing appends. */
export function readPage(document: Doc): InventoryPageInfo {
  return {
    total: count(document?.['total']),
    offset: count(document?.['offset']) ?? 0,
    limit: count(document?.['limit']),
    revision: count(document?.['revision']),
  };
}

/** One edge row: `source`, `target` and the relation as `type` (or `relation_type`). */
function readEdge(row: unknown): InventoryEdge | undefined {
  if (!isRecord(row)) return undefined;
  const source = text(row['source']);
  const target = text(row['target']);
  if (source === '' || target === '') return undefined;
  return { source, target, type: text(row['type'] ?? row['relation_type']) };
}

/**
 * A neighbourhood: `get_subgraph`'s `nodes`, or `get_entities_by_ids`'
 * `results`. `readEntity` reads through the `{entity, score}` nesting.
 */
export function readSubgraph(document: Doc): InventorySubgraph {
  const rows = Array.isArray(document?.['nodes'])
    ? (document['nodes'] as readonly unknown[])
    : Array.isArray(document?.['results'])
      ? (document['results'] as readonly unknown[])
      : [];
  const nodes = rows.map(readEntity).filter((node) => node !== undefined);
  const edgeRows = Array.isArray(document?.['edges']) ? (document['edges'] as readonly unknown[]) : [];
  const edges = edgeRows.map(readEdge).filter((edge) => edge !== undefined);
  return {
    nodes,
    edges,
    truncated: document?.['truncated'] === true,
    reachableTotal: count(document?.['reachable_total']),
    revision: count(document?.['revision']),
    error: text(document?.['error']),
  };
}
