/**
 * Where the tab strip of a console item is drawn (issue 4788): under the page's
 * own title and description, so every page reads title, one line, tabs, content.
 * The outlet puts the strip above the page, as it always did, unless the page
 * draws `<ItemTabsSlot />` itself.
 */
import { createContext, useContext, useLayoutEffect, type ReactNode } from 'react';

interface Slot {
  readonly strip: ReactNode;
  readonly claim: (claimed: boolean) => void;
}

const SlotContext = createContext<Slot | null>(null);

export const ItemTabsSlotProvider = SlotContext.Provider;

/** The strip of the page's item, in place; nothing when the page has no strip. */
export function ItemTabsSlot(): ReactNode {
  const slot = useContext(SlotContext);
  const claim = slot?.claim;
  useLayoutEffect(() => {
    claim?.(true);
    return () => claim?.(false);
  }, [claim]);
  return slot?.strip ?? null;
}
