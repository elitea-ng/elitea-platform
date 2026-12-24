/**
 * The two panes of Admin › Configuration: the section list and the form.
 *
 * Wide window: two columns, the list stays in view (sticky, with its own scroll
 * when it is taller than the window) while the page scrolls the form. Narrow
 * window: one column, the list above the form, as the Branding page does.
 *
 * Choosing a section moves the view to the START of its form and puts keyboard
 * focus there. Without that, a section low in the list opened its form at the
 * top of a page that was still scrolled down, out of view. The first section
 * the page picks by itself does not move anything.
 */
import { useEffect, useRef, type ReactNode } from 'react';

import Box from '@mui/material/Box';

import { t } from '@/shared/i18n';

export interface ConfigurationLayoutProps {
  readonly activeId: string | undefined;
  readonly nav: ReactNode;
  readonly children: ReactNode;
}

export const CONFIGURATION_NARROW_QUERY = '@media (max-width: 64rem)';

export const configurationLayoutSx = {
  display: 'grid',
  gridTemplateColumns: '16rem minmax(0, 1fr)',
  gap: '1.5rem',
  alignItems: 'start',
  [CONFIGURATION_NARROW_QUERY]: { gridTemplateColumns: 'minmax(0, 1fr)' },
} as const;

export const configurationNavSx = {
  position: 'sticky',
  top: 0,
  // Room for the page header and the tabs above it: the last rows stay reachable
  // before the page has scrolled.
  maxHeight: 'calc(100vh - 10rem)',
  overflowY: 'auto',
  [CONFIGURATION_NARROW_QUERY]: { position: 'static', maxHeight: 'none', overflowY: 'visible' },
} as const;

export function ConfigurationLayout({ activeId, nav, children }: ConfigurationLayoutProps): ReactNode {
  const formRef = useRef<HTMLDivElement>(null);
  const previousId = useRef<string | undefined>(activeId);

  useEffect(() => {
    const previous = previousId.current;
    previousId.current = activeId;
    if (previous === undefined || activeId === undefined || previous === activeId) return;
    const form = formRef.current;
    if (form === null) return;
    form.scrollIntoView?.({ block: 'start' });
    form.focus({ preventScroll: true });
  }, [activeId]);

  return (
    <Box sx={configurationLayoutSx} data-testid="admin-configuration-layout">
      <Box sx={configurationNavSx} data-testid="admin-configuration-nav-pane">
        {nav}
      </Box>
      <Box
        component="section"
        ref={formRef}
        tabIndex={-1}
        aria-label={t('pages.admin.configuration.form', 'Section settings')}
        data-testid="admin-configuration-form-pane"
        sx={{ minWidth: 0, outline: 'none' }}
      >
        {children}
      </Box>
    </Box>
  );
}
