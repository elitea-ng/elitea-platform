/**
 * Whether Home is the break-glass request (ADR-0059 decision 6, the failure
 * states: "The caller holds only `emergency_access`"; R3.3b, issue 2612).
 *
 * The capability document opens the Break-glass item alone, and the caller
 * may ask for an elevation: there is nothing else in the console, so Home is
 * the request form, not a redirect to the item. The test reads the items the
 * document opens and its actions, never a role name, so a custom role that
 * holds only `access.breakglass.request` gets the same Home.
 */
import type { AdminConsoleNavArea } from './adminConsoleAreas';
import { ADMIN_ITEM } from './adminItemIds';
import { BREAK_GLASS_ACTION, type ConsoleActionAccess } from './breakGlassPermissions';

export function homeIsTheRequest(areas: readonly AdminConsoleNavArea[], access: ConsoleActionAccess): boolean {
  const items = areas.flatMap((area) => area.items);
  return items.length === 1 && items[0]?.id === ADMIN_ITEM.breakGlass && access.mayUse(BREAK_GLASS_ACTION.request);
}
