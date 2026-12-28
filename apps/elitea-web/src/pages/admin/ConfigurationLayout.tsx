/**
 * The layout of Console › Configuration (issue 4788): the names in one column
 * and the form beside it; under 64rem the names stand above the form. The
 * page scrolls as a whole: the list has no scroll area of its own.
 *
 * When another section is chosen, the form takes the focus so that a person
 * on a keyboard or a screen reader lands on what they chose.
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
  gridTemplateColumns: '14rem minmax(0, 1fr)',
  gap: 3,
  alignItems: 'start',
  [CONFIGURATION_NARROW_QUERY]: { gridTemplateColumns: 'minmax(0, 1fr)' },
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
      <Box data-testid="admin-configuration-nav-pane">{nav}</Box>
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
