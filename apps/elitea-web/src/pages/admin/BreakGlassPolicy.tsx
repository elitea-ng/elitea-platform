/**
 * Security > Break-glass > Policy: the durations, caps, request lifetime,
 * review times and the approval switch of break-glass elevations (the
 * `break_glass` configuration section).
 *
 * This is the one editor of the section (issue 4200). The Configuration page
 * has no row for it (issue 4788) and the old address opens this page
 * (`./configurationAnchors`); it mounts no second form. The form is the
 * shared section form (`./ConfigSectionView`) over the one section, so the
 * save, its dangerous action guard and the server's section access are the
 * same.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { ConfigurationSectionActions } from './ConfigurationSectionActions';
import { ConfigurationSectionForm } from './ConfigurationSectionForm';
import { useAdminBreakGlassPolicy, type AdminConfigurationPageState } from './useAdminConfigurationPage';

function Banners({ state }: { readonly state: AdminConfigurationPageState }): ReactNode {
  return (
    <>
      {state.saveError === undefined ? null : (
        <Alert severity="error" onClose={state.onDismissError} data-testid="break-glass-policy-error">
          {state.saveError === 'save'
            ? t('pages.admin.configuration.error.save', 'Failed to save this section.')
            : state.saveError}
        </Alert>
      )}
      {state.savedAt === undefined ? null : (
        <Alert severity="success" onClose={state.onDismissSaved} data-testid="break-glass-policy-saved">
          {t('pages.admin.configuration.saved', 'Configuration saved.')}
        </Alert>
      )}
    </>
  );
}

export function BreakGlassPolicy(): ReactNode {
  const state = useAdminBreakGlassPolicy();
  const section = state.activeSection;
  // The section is not published to this caller (or the list is still loading): no form.
  if (section === undefined) return null;
  const failure = state.valuesError ?? state.unavailableReason;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }} data-testid="break-glass-policy">
      <Typography variant="headingSmall" component="h3">
        {t('pages.admin.breakGlass.policy.title', 'Policy')}
      </Typography>
      {section.description === undefined || section.description === '' ? null : (
        <Typography variant="bodySmall" color="role.text">
          {section.description}
        </Typography>
      )}
      <Banners state={state} />
      {state.sectionReadOnly ? (
        <Alert severity="info" data-testid="break-glass-policy-view-only">
          {t(
            'pages.admin.configuration.sectionViewOnly',
            'View only. Your roles can see this section but not change it.',
          )}
        </Alert>
      ) : null}
      {failure === undefined ? null : (
        <Alert severity="warning" data-testid="break-glass-policy-unavailable">
          {failure === 'load' ? t('pages.admin.configuration.error.load', 'Failed to load this section.') : failure}
        </Alert>
      )}
      {failure !== undefined ? null : state.isLoadingValues ? (
        <Typography variant="bodyMedium" color="role.text">
          {t('pages.admin.configuration.loading', 'Loading configuration…')}
        </Typography>
      ) : (
        <>
          <ConfigurationSectionForm
            fields={section.fields ?? []}
            values={state.values}
            disabled={state.readOnly || state.isSaving}
            onChange={state.onFieldChange}
          />
          <ConfigurationSectionActions state={state} />
        </>
      )}
    </Box>
  );
}
