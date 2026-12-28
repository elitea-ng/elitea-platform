/**
 * The settings of a page's subject (issue 4788): every section the server
 * lists for the caller that is placed at `home` (`configurationPlacement.ts`),
 * each as the shared form. A caller who may read none of them sees one line.
 */
import { useEffect, useRef, useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { useAdminDeepLink } from './adminDeepLink';
import { configFailureReason, useAdminConfigSections } from './api/adminConfigurationApi';
import { formOfSection, sectionsAt, type SectionHome } from './configurationPlacement';
import { ConfigSectionEditor } from './ConfigSectionEditor';

interface ConfigSectionsOnPageProps {
  readonly home: SectionHome;
  /** The forms stand below a table or another panel, so a single form needs its own title too. */
  readonly belowOtherContent?: boolean;
}

export function ConfigSectionsOnPage({ home, belowOtherContent = false }: ConfigSectionsOnPageProps): ReactNode {
  const query = useAdminConfigSections();
  const sections = sectionsAt(query.data ?? [], home);
  const failure = query.error == null ? undefined : (configFailureReason(query.error) ?? 'load');
  const [anchor, setAnchor] = useState('');
  useAdminDeepLink(({ hash }) => setAnchor(hash));
  const scrolledTo = useRef('');
  const count = sections.length;
  useEffect(() => {
    if (anchor === '' || count === 0 || scrolledTo.current === anchor) return;
    scrolledTo.current = anchor;
    document.getElementById(`admin-section-${anchor}`)?.scrollIntoView?.({ block: 'start' });
  }, [anchor, count]);
  return (
    <Box data-testid={`admin-settings-${home}`} sx={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
      {query.isLoading ? <LinearProgress /> : null}
      {failure === undefined ? null : (
        <Alert severity="warning" data-testid="admin-configuration-sections-error">
          {failure === 'load' ? t('pages.admin.configuration.error.sections', 'Failed to load the configuration sections.') : failure}
        </Alert>
      )}
      {!query.isLoading && failure === undefined && sections.length === 0 ? (
        <Typography variant="bodyMedium" sx={{ color: 'role.textMuted' }} data-testid="admin-settings-empty">
          {t('pages.admin.configuration.noneForYou', 'Your roles open none of these settings.')}
        </Typography>
      ) : null}
      {sections.map((section) => (
        <ConfigSectionEditor key={section.id} section={formOfSection(section)} showTitle={belowOtherContent || sections.length > 1} />
      ))}
    </Box>
  );
}
