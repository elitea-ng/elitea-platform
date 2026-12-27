/**
 * The level of a console item, with two more kinds of id (issue 4788):
 *
 *  - `home:<home>` is the best level the caller has on the sections placed at
 *    that home (`configurationPlacement.ts`). The section list holds only what
 *    the caller may read, and each section carries the level of its OWN
 *    permission pair, so the answer is the server's and no permission is
 *    widened.
 *  - `any:<id>+<id>` is the best level of its parts.
 *
 * The nav, the route guard and the tab strips ask for an item by its id, so a
 * page whose console item is closed to a caller still opens, with the part the
 * caller may see, when `standsFor` / `tabItems` name one of these ids.
 */
import { useCallback } from 'react';

import type { ConsoleItemLevel } from './adminConsoleAreas';
import { useAdminConfigSections, type AdminConfigSection } from './api/adminConfigurationApi';
import { bestHomeLevel } from './configurationPlacement';

type Level = ReturnType<ConsoleItemLevel>;

const HOME = 'home:';
const ANY = 'any:';

function best(levels: readonly Level[]): Level {
  if (levels.includes('write')) return 'write';
  if (levels.includes('read')) return 'read';
  return levels.includes(undefined) ? undefined : null;
}

/**
 * The level function over a console level and the caller's section list
 * (`undefined` while it loads, `failed` when it could not be read: no section
 * opens anything then).
 */
export function composeSectionLevel(
  base: ConsoleItemLevel,
  sections: readonly Pick<AdminConfigSection, 'id' | 'page' | 'level'>[] | undefined,
  failed = false,
): ConsoleItemLevel {
  const level = (id: string): Level => {
    if (id.startsWith(ANY)) return best(id.slice(ANY.length).split('+').map(level));
    if (!id.startsWith(HOME)) return base(id);
    if (sections === undefined) return failed ? null : undefined;
    return bestHomeLevel(sections, id.slice(HOME.length));
  };
  return level;
}

export function useSectionAwareLevel(base: ConsoleItemLevel, enabled: boolean): ConsoleItemLevel {
  const query = useAdminConfigSections({ enabled });
  const { data, isError } = query;
  return useCallback(composeSectionLevel(base, data, isError), [base, data, isError]);
}
