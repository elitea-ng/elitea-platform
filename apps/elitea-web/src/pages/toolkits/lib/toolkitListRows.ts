/**
 * The toolkits / MCPs list's row helpers (`../Toolkits.tsx`): a generated
 * `ToolkitInstance` as the list's item and the "Types" filter's entries. The
 * search and the types filter themselves run on the server.
 */
import type { ToolkitListItem } from '@/features/toolkits';
import type { ToolkitInstance } from '@/shared/api/generated/model';

/** `settings` narrowed to the two string fields `ToolkitListItem`/`toolkitDisplayName`'s fallback chain actually reads — `ToolkitInstance.settings` is an untyped `Record<string, unknown>` (arbitrary per-type JSON), not directly assignable to `ToolkitListItem`'s narrower shape. */
export function toListItem(row: ToolkitInstance): ToolkitListItem {
  const settings = row.settings;
  const eliteaTitle = typeof settings['elitea_title'] === 'string' ? settings['elitea_title'] : undefined;
  const configurationTitle = typeof settings['configuration_title'] === 'string' ? settings['configuration_title'] : undefined;
  return {
    id: row.id,
    name: row.name,
    type: row.type,
    ...((eliteaTitle !== undefined || configurationTitle !== undefined) && {
      settings: {
        ...(eliteaTitle !== undefined && { elitea_title: eliteaTitle }),
        ...(configurationTitle !== undefined && { configuration_title: configurationTitle }),
      },
    }),
  };
}

/** `tagList` — the "Types" filter's entries: every distinct toolkit TYPE seen so far, name-sorted. Simpler than `useLoadToolkits.ts`'s own `buildProjectWideTagList` (the full schema-catalogue-derived list): that hook's `toolkitSchemas`/label-lookup machinery (`useGetCurrentToolkitSchemas`) is not exported from `features/toolkits`' public `index.ts` either (same §3.5 budget ceiling — see that barrel's own doc comment), so this reads the raw `type` string directly, same "presentation-layer, not a full re-implementation" scope every other disclosed gap in this unit takes. */
export function toTypeTagList(types: readonly string[]): { readonly id: number; readonly name: string }[] {
  return [...new Set(types)].sort((a, b) => a.localeCompare(b)).map((name, index) => ({ id: index + 1, name }));
}
