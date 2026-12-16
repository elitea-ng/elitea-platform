/**
 * Turning a cited NAME into the id of an entity the graph holds.
 *
 * THE ENGINE DOES NOT CHECK ITS CITATIONS. `citations_in`
 * (services/elitea-inventory-engine/src/investigate/mod.rs) cites every
 * backticked span of the answer longer than two characters, so `npm install`
 * or `true` arrive as `{entity_name}` beside real entity names. Opening one
 * blindly closed the drawer onto a "not found" pane.
 *
 * AND THE BROWSER NEEDS THE ID. `get_entity` resolves a name, but
 * `get_entity_neighbors` takes an exact node id, and the list highlights its
 * selected row by id. So a citation is resolved through `get_entity` first;
 * the caller opens the id it answers, or marks the chip as not in the graph.
 */
import {
  INVENTORY_FAMILY,
  inventoryDocuments,
  runInventoryTool,
  type InventoryTarget,
} from '@/entities/inventory';

/** The id of the entity `name` refers to, or null when the graph holds none. */
export async function resolveCitedEntity(target: InventoryTarget, name: string): Promise<string | null> {
  try {
    const run = await runInventoryTool(target, INVENTORY_FAMILY, 'get_entity', {
      entity_name: name,
      include_relations: false,
      output_format: 'json',
    });
    const entity = inventoryDocuments.entity(run.document);
    return entity === undefined || entity.id === '' ? null : entity.id;
  } catch {
    // The engine refuses an unknown name as `resource_not_found`, which
    // `runInventoryTool` throws. Any other failure reads the same to the user:
    // this chip does not lead anywhere right now.
    return null;
  }
}
