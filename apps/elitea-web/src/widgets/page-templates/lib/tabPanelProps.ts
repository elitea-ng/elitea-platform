import type { PageToolbarTabsConfig } from '@/widgets/page-header';

/** Under tabs the body is the panel of the selected tab, with its name. With no tab selected it is no panel. */
export function tabPanelProps(tabs: PageToolbarTabsConfig | undefined): { readonly role?: 'tabpanel'; readonly 'aria-label'?: string } {
  const selectedIndex = tabs?.selectedIndex ?? false;
  const label = selectedIndex === false ? undefined : tabs?.items[selectedIndex]?.label;
  return label === undefined ? {} : { role: 'tabpanel', 'aria-label': label };
}
