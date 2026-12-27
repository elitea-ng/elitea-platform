/**
 * The ONE form of a Configuration section (issue 4788), drawn the same way on
 * every page that shows a section: the title, one sentence, the fields, and
 * Save and Discard that stay in view. The states of a section (not served
 * here, failed, loading) are one line each. Read-only mode, the dangerous
 * action dialogs, the elevation and the unsaved-changes guard come with it.
 */
import { useEffect, useRef, type ComponentType, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { AdminMcpServersEditor } from './AdminMcpServersEditor';
import { MCP_SERVERS_MANAGED_SURFACE } from './api/adminMcpServersApi';
import type { AdminConfigSection } from './api/adminConfigurationApi';
import { ConfigurationSectionActions } from './ConfigurationSectionActions';
import { ConfigurationSectionPanel } from './ConfigurationSectionPanel';
import type { ConfigSectionState } from './useAdminConfigurationPage';

/** The state a form needs: a section's state, with or without the page's `reset`. */
type FormState = Omit<ConfigSectionState, 'reset'>;
import { UnsavedChangesGuard } from './UnsavedChangesGuard';

/** The sections that bring an editor of their own, keyed by the server's `managed_surface`. */
const MANAGED_SECTION_EDITORS: Readonly<Record<string, ComponentType>> = {
  [MCP_SERVERS_MANAGED_SURFACE]: AdminMcpServersEditor,
};

function managedEditorFor(section: AdminConfigSection): ComponentType | undefined {
  const surface = section.managed_surface;
  return surface === undefined ? undefined : MANAGED_SECTION_EDITORS[surface];
}

function SectionBody({ state, section }: { readonly state: FormState; readonly section: AdminConfigSection }): ReactNode {
  const ManagedEditor = managedEditorFor(section);
  if (ManagedEditor !== undefined) return <ManagedEditor />;
  if (state.unavailableReason !== undefined) {
    return (
      <Alert severity="info" data-testid="admin-configuration-unavailable">
        {state.unavailableReason}
      </Alert>
    );
  }
  if (state.valuesError !== undefined) {
    return (
      <Alert severity="warning" data-testid="admin-configuration-values-error">
        {state.valuesError === 'load' ? t('pages.admin.configuration.error.load', 'Failed to load this section.') : state.valuesError}
      </Alert>
    );
  }
  if (state.isLoadingValues) {
    return (
      <Typography variant="bodyMedium" sx={{ color: 'role.textMuted' }}>
        {t('pages.admin.configuration.loading', 'Loading configuration…')}
      </Typography>
    );
  }
  return (
    <>
      <ConfigurationSectionPanel
        section={section}
        values={state.values}
        status={state.status}
        disabled={state.readOnly || state.isSaving}
        sectionReadOnly={state.sectionReadOnly}
        onChange={state.onFieldChange}
      />
      <ConfigurationSectionActions state={state} />
    </>
  );
}

/** An alert that takes the focus when it appears: the Save bar has just gone, so the focus would be lost. */
function FocusedAlert({ at, ...props }: { readonly at: unknown } & Parameters<typeof Alert>[0]): ReactNode {
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    ref.current?.focus();
  }, [at]);
  return <Alert ref={ref} tabIndex={-1} {...props} />;
}

function Messages({ state }: { readonly state: FormState }): ReactNode {
  return (
    <>
      {state.saveError === undefined ? null : (
        <FocusedAlert at={state.saveError} severity="error" onClose={state.onDismissError} data-testid="admin-configuration-error">
          {state.saveError === 'save' ? t('pages.admin.configuration.error.save', 'Failed to save this section.') : state.saveError}
        </FocusedAlert>
      )}
      {state.savedAt === undefined ? null : (
        <FocusedAlert at={state.savedAt} severity="success" onClose={state.onDismissSaved} data-testid="admin-configuration-saved">
          {t('pages.admin.configuration.saved', 'Configuration saved.')}
        </FocusedAlert>
      )}
    </>
  );
}

export interface ConfigSectionViewProps {
  readonly section: AdminConfigSection;
  readonly state: FormState;
  /** `h2` under a page title, `h3` under a group heading. */
  readonly heading?: 'h2' | 'h3';
  /** False on a page whose only section is its subject: the page's title is the section's. */
  readonly showTitle?: boolean;
}

export function ConfigSectionView({ section, state, heading = 'h2', showTitle = true }: ConfigSectionViewProps): ReactNode {
  const titleId = `admin-section-title-${section.id}`;
  return (
    <Box
      component="section"
      id={`admin-section-${section.id}`}
      {...(showTitle ? { 'aria-labelledby': titleId } : { 'aria-label': section.title })}
      data-testid={`admin-section-${section.id}`}
      sx={{ display: 'flex', flexDirection: 'column', gap: 2, maxWidth: '45rem', minWidth: 0 }}
    >
      <UnsavedChangesGuard dirty={state.isDirty} />
      {showTitle ? (
        <Typography id={titleId} variant={heading === 'h2' ? 'headingMedium' : 'headingSmall'} component={heading}>
          {section.title}
        </Typography>
      ) : null}
      <Messages state={state} />
      <SectionBody state={state} section={section} />
    </Box>
  );
}
