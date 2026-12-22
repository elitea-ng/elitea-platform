import type { ReactNode } from 'react';

import Box from '@mui/material/Box';

import { PageFrame, PageHeader } from '@/shared/ui/page-frame';

export interface AdminPageTemplateProps {
  /** The page's one `h1`. */
  readonly title: ReactNode;
  /** One line under the title. */
  readonly subtitle?: ReactNode;
  /** Controls on the right of the title: search, buttons. */
  readonly actions?: ReactNode;
  /** Lines above the tabs: view only, a hint. */
  readonly notices?: ReactNode;
  /** The tabs, or the row of filters of a list. */
  readonly tabs?: ReactNode;
  /** The content, with the errors above it, or what the page shows in its place: loading, empty, an error. */
  readonly children: ReactNode;
  /** The pager under the content. It gets no box of its own: a pager that draws nothing leaves no gap. */
  readonly footer?: ReactNode;
  /** The dialogs and drawers the page opens. */
  readonly overlays?: ReactNode;
}

// As in `pages/admin/Users.tsx`: the content takes the rest of the page's height, one step above its pager.
const contentSx = { display: 'flex', flexDirection: 'column', flex: 1, minHeight: 0, gap: 1 } as const;

/**
 * An admin console page (ADR-0062 stage 3, template Ш5): `PageFrame` and
 * `PageHeader`, then the zones today's admin pages put under them, in their
 * order (`pages/admin/Users.tsx`, `Projects.tsx`): notices, tabs, the content
 * with its pager, the overlays. The page gives each zone its content, also
 * for the loading, empty, error and no-access states. No screen uses it yet:
 * screens move in stage 5.
 */
export function AdminPageTemplate({
  title,
  subtitle,
  actions,
  notices,
  tabs,
  children,
  footer,
  overlays,
}: AdminPageTemplateProps): ReactNode {
  return (
    <PageFrame>
      <PageHeader title={title} subtitle={subtitle} actions={actions} />
      {notices}
      {tabs}
      <Box sx={contentSx}>
        {children}
        {footer}
      </Box>
      {overlays}
    </PageFrame>
  );
}
