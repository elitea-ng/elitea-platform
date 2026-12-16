/**
 * Which configured sources a new source would duplicate (issue 3924).
 *
 * Two sources on the same repository and branch work, but they cost more than
 * one wider source: each run clones the repository, loads and saves the whole
 * graph and relabels every community again, the two runs cannot overlap (one
 * run holds the graph at a time), and a file both select is read by the model
 * twice. Widening the existing source's scope reads only the files it adds.
 * So the Add Source dialog warns, naming the sources it would duplicate; it
 * does not refuse — a different credential or lifecycle is a fair reason.
 */
import { inventoryConfig, type InventorySettings } from '@/entities/inventory';

/** What the comparison needs of a project toolkit. */
interface RepositoryRow {
  readonly name: string;
  /** Normalised repository identity; '' when the toolkit names none. */
  readonly repository: string;
  /** The toolkit's default branch. */
  readonly branch: string;
}

/**
 * For a candidate toolkit, the names of the configured sources that read the
 * same repository on the same branch. A configured source reads its scope's
 * branch when it sets one (`source_configs`), else its toolkit's default; a
 * new source has no scope yet, so it reads its toolkit's default.
 */
export function sameRepositorySources(
  candidate: RepositoryRow,
  configuredIds: readonly string[],
  toolkits: ReadonlyMap<string, RepositoryRow>,
  settings: InventorySettings,
): readonly string[] {
  if (candidate.repository === '') return [];
  const names: string[] = [];
  for (const id of configuredIds) {
    const row = toolkits.get(id);
    if (row === undefined || row.repository !== candidate.repository) continue;
    const scoped = inventoryConfig.sourceConfig(settings, id).branch.trim();
    const branch = scoped === '' ? row.branch : scoped;
    if (branch === candidate.branch) names.push(row.name);
  }
  return names;
}
