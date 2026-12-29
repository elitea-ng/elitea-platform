import { createContext, useContext, type ReactNode } from 'react';

import { usePageCrumbs } from '../page-chrome';

/**
 * The name the Settings menu gives the open page ("Webhooks", "Analytics").
 *
 * A merged page is made of parts that were pages of their own, and each part
 * still names itself in its header ("Inbound webhooks", "Usage"). The title row
 * must name the menu entry the person clicked, so the layout provides that name
 * here and a part's header registers it in place of its own.
 */
const SettingsPageTitleContext = createContext<string | undefined>(undefined);

export function SettingsPageTitleProvider({ title, children }: { readonly title: string; readonly children: ReactNode }): ReactNode {
  return <SettingsPageTitleContext.Provider value={title === '' ? undefined : title}>{children}</SettingsPageTitleContext.Provider>;
}

/** The menu entry's name for the open page; undefined off the menu (a create form) or outside the layout. */
export function useSettingsPageTitle(): string | undefined {
  return useContext(SettingsPageTitleContext);
}

/** Names the page in the shell's title row; the page's own header may not (AI Providers, Analytics). */
export function SettingsPageCrumb({ title }: { readonly title: string }): null {
  usePageCrumbs([{ label: title }]);
  return null;
}
