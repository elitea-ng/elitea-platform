/**
 * Whether the caller opens a console item that can hold a setting (issue 4788).
 * A caller who opens none is never asked for the section list: the answer would
 * be a refusal.
 */
import { useAdminConsole } from './api/adminConsoleApi';
import { SETTING_CONSOLE_ITEMS } from './configurationPlacement';

export function useHoldsSettings(): boolean {
  const { itemLevel } = useAdminConsole();
  return SETTING_CONSOLE_ITEMS.some((id) => ['read', 'write'].includes(String(itemLevel(id))));
}
