/**
 * The list of the sections of Configuration (issue 4788): the names, one under
 * the other, and nothing else. No groups, no cards, no search box, no links to
 * other pages, no scroll area of its own. The list is the server's: it names
 * only the sections the caller may read. A section this deployment cannot
 * serve says so in a second line.
 */
import type { ReactNode } from 'react';

import List from '@mui/material/List';
import ListItemButton from '@mui/material/ListItemButton';
import ListItemText from '@mui/material/ListItemText';

import { t } from '@/shared/i18n';

import type { AdminConfigSection } from './api/adminConfigurationApi';

export interface ConfigurationSectionNavProps {
  readonly sections: readonly AdminConfigSection[];
  readonly activeId: string | undefined;
  readonly onSelect: (sectionId: string) => void;
}

export function ConfigurationSectionNav({ sections, activeId, onSelect }: ConfigurationSectionNavProps): ReactNode {
  return (
    <nav aria-label={t('pages.admin.configuration.sections', 'Configuration sections')}>
      {/* `component="div"`: `ListItemButton` renders a `<div>`, and a `<ul>` of divs is an axe `list` violation. */}
      <List component="div" dense disablePadding>
        {sections.map((section) => (
          <ListItemButton
            key={section.id}
            selected={section.id === activeId}
            aria-current={section.id === activeId ? 'true' : undefined}
            onClick={() => {
              onSelect(section.id);
            }}
            data-testid={`admin-configuration-section-${section.id}`}
          >
            <ListItemText
              primary={section.title}
              secondary={
                section.unavailable_reason === undefined || (section.managed_surface ?? '') !== ''
                  ? undefined
                  : t('pages.admin.configuration.sectionUnavailable', 'Not available here')
              }
            />
          </ListItemButton>
        ))}
      </List>
    </nav>
  );
}
