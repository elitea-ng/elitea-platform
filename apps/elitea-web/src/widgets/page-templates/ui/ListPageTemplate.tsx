import type { ReactNode } from 'react';

import Box from '@mui/material/Box';

import { PageToolbar, pageBodySx, pageSx, type PageToolbarProps } from '@/widgets/page-header';

export interface ListPageTemplateProps {
  /**
   * The row at the top: tabs or a count, the search, Filters, the buttons.
   * A list whose controls are all in the side panel has no toolbar.
   */
  readonly toolbar?: PageToolbarProps | undefined;
  /**
   * What the list puts in the shell's right panel: a `SidePanelTab` with its
   * filters, or an `EntityListSidebar`, which also draws its summary bar here,
   * above the list, while the panel is closed.
   */
  readonly sidePanel?: ReactNode;
  /** The cards, the table or the rows, or what the page shows in their place: loading, empty, an error. */
  readonly children: ReactNode;
  /** The dialogs the page opens. */
  readonly overlays?: ReactNode;
}

/**
 * A list page (ADR-0062 stage 3): the frame today's lists write by hand
 * around `PageToolbar` (`pages/credentials/CredentialsList.tsx`,
 * `pages/apps/Apps.tsx`) or `EntityListSidebar`
 * (`pages/agents/AgentsWorkshop.tsx`). The toolbar stays in place and the body
 * scrolls. The title is the shell's. No screen uses it yet: screens move in
 * stage 5.
 */
export function ListPageTemplate({ toolbar, sidePanel, children, overlays }: ListPageTemplateProps): ReactNode {
  return (
    <Box sx={pageSx}>
      {toolbar === undefined ? null : <PageToolbar {...toolbar} />}
      {sidePanel}
      <Box sx={pageBodySx} {...tabPanelProps(toolbar?.tabs)}>
        {children}
      </Box>
      {overlays}
    </Box>
  );
}

/** Under tabs the body is the panel of the selected tab, with its name. With no tab selected it is no panel. */
function tabPanelProps(tabs: PageToolbarProps['tabs']): { readonly role?: 'tabpanel'; readonly 'aria-label'?: string } {
  const selectedIndex = tabs?.selectedIndex ?? false;
  const label = selectedIndex === false ? undefined : tabs?.items[selectedIndex]?.label;
  return label === undefined ? {} : { role: 'tabpanel', 'aria-label': label };
}
