/**
 * Discard and Save under a Configuration section's form. Save goes through
 * the catalogue mode guard: the `catalogue` section warns before switching
 * to approved_only while connectors in use have no approved request (#1501).
 * A save of the Maintenance section asks for a reason in the one
 * confirmation dialog first (ADR-0059 R3.8b, issue 2614): turning the mode
 * on is a dangerous action, and the server, which cannot tell that from the
 * request alone, asks a reason of every save of the section. A save of the
 * Agentic Administration section asks only when it widens it (the form knows
 * the stored and the edited value, ADR-0064 section 9). Every other section
 * saves at once.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';

import { t } from '@/shared/i18n';

import { useCatalogueModeGuard } from './CatalogueModeGuard';
import {
  AGENTIC_WIDEN_ACTION,
  AGENTIC_WIDEN_CRITICAL_ACTION,
  CODING_CLIENTS_WIDEN_ACTION,
  MAINTENANCE_ON_ACTION,
  PROJECT_BACKUPS_WIDEN_ACTION,
  SECRET_HOSTS_OFF_ACTION,
} from './api/adminConfigurationApi';
import { useAdminDangerousConfirm } from './useAdminDangerousConfirm';
import type { ConfigSectionState } from './useAdminConfigurationPage';

export function ConfigurationSectionActions({ state }: { readonly state: Omit<ConfigSectionState, 'reset'> }): ReactNode {
  const dangerous = useAdminDangerousConfirm();
  const save = (): void => {
    if (state.agenticSave !== undefined) {
      const critical = state.agenticSave === 'widen_critical';
      dangerous.ask({
        action: critical ? AGENTIC_WIDEN_CRITICAL_ACTION : AGENTIC_WIDEN_ACTION,
        title: t('pages.admin.configuration.agenticWiden.title', 'Widen agentic administration'),
        change: critical
          ? t(
              'pages.admin.configuration.agenticWiden.criticalChange',
              'This lets AI clients prepare plans, or apply critical plans from a client. It is recorded as a security signal.',
            )
          : t(
              'pages.admin.configuration.agenticWiden.change',
              'This turns a part of agentic administration on or raises a limit. It is recorded as a security signal.',
            ),
        reach: { count: undefined, unit: 'people' },
        target: 'agentic_administration',
        confirmLabel: t('pages.admin.configuration.save', 'Save'),
        run: (reason) => state.onSave(reason),
      });
      return;
    }
    if (state.codingClientsSave) {
      dangerous.ask({
        action: CODING_CLIENTS_WIDEN_ACTION,
        title: t('pages.admin.configuration.codingClientsWiden.title', 'Widen coding clients'),
        change: t(
          'pages.admin.configuration.codingClientsWiden.change',
          'This lets coding clients sign in to an endpoint that was off, or for longer. Sessions that turning an endpoint off ended do not come back. It is recorded as a security signal.',
        ),
        reach: { count: undefined, unit: 'people' },
        target: 'coding_clients',
        confirmLabel: t('pages.admin.configuration.save', 'Save'),
        run: (reason) => state.onSave(reason),
      });
      return;
    }
    if (state.projectBackupsSave) {
      dangerous.ask({
        action: PROJECT_BACKUPS_WIDEN_ACTION,
        title: t('pages.admin.configuration.projectBackupsWiden.title', 'Widen project backups'),
        change: t(
          'pages.admin.configuration.projectBackupsWiden.change',
          'This lets project administrators put passwords and keys, or the chats of other members, into a backup file. It is recorded as a security signal.',
        ),
        reach: { count: undefined, unit: 'people' },
        target: 'project_backups',
        confirmLabel: t('pages.admin.configuration.save', 'Save'),
        run: (reason) => state.onSave(reason),
      });
      return;
    }
    if (state.secretHostsOff) {
      dangerous.ask({
        action: SECRET_HOSTS_OFF_ACTION,
        title: t('pages.admin.configuration.secretHostsOff.title', 'Turn off the requirement of allowed hosts'),
        change: t(
          'pages.admin.configuration.secretHostsOff.change',
          'A project secret without a list of allowed hosts is sent to any host again. It is recorded as a security signal.',
        ),
        reach: { count: undefined, unit: 'people' },
        target: 'default_secrets',
        confirmLabel: t('pages.admin.configuration.save', 'Save'),
        run: (reason) => state.onSave(reason),
      });
      return;
    }
    // Only turning the mode on asks for a reason: the server classifies the save
    // from the stored value and asks the same, so an edit of the text or a switch
    // off goes at once.
    if (state.maintenanceSave !== 'on') {
      state.onSave();
      return;
    }
    dangerous.ask({
      action: MAINTENANCE_ON_ACTION,
      title: t('pages.admin.configuration.maintenanceOn.title', 'Turn maintenance mode on'),
      change: t(
        'pages.admin.configuration.maintenanceOn.change',
        'Every request from a caller without administration access is answered with the maintenance page until the mode is turned off.',
      ),
      reach: { count: undefined, unit: 'people' },
      target: 'maintenance',
      confirmLabel: t('pages.admin.configuration.maintenanceOn.confirm', 'Turn on'),
      run: (reason) => state.onSave(reason),
    });
  };
  const guard = useCatalogueModeGuard(state.activeSection?.id, state.values, state.isDirty, save);
  // The bar is there only while the section has changes (issue 4788): an untouched
  // page shows no Save buttons, and a view-only section never shows one.
  const shown = !state.readOnly && !state.sectionReadOnly && (state.isDirty || state.isSaving);
  const subject = state.activeSection?.title ?? '';
  // Composed outside `t`, so the section is named whatever the bundle holds.
  const named = (label: string): string => (subject === '' ? label : `${label} — ${subject}`);
  const saveText = t('pages.admin.configuration.save', 'Save');
  const discardText = t('pages.admin.configuration.discard', 'Discard');
  return (
    <>
      {guard.warning}
      {shown ? (
        <Box
          data-testid="admin-configuration-actions"
          sx={{
            display: 'flex',
            gap: 1,
            position: 'sticky',
            // The pages pad their scroll area by 2: the bar sticks to the very edge, with nothing under it.
            bottom: (theme) => theme.spacing(-2),
            marginBottom: -2,
            paddingBottom: 2,
            zIndex: 1,
            paddingY: 1,
            backgroundColor: 'role.surface',
            borderTop: '1px solid',
            borderColor: 'role.border',
          }}
        >
          <Button
            size="small"
            variant="secondary"
            disabled={state.isSaving}
            aria-label={named(discardText)}
            onClick={state.onDiscard}
            sx={{ textTransform: 'none' }}
          >
            {discardText}
          </Button>
          <Button
            size="small"
            variant="elitea"
            color="primary"
            disabled={state.isSaving}
            aria-label={named(saveText)}
            onClick={guard.onSave}
            sx={{ textTransform: 'none' }}
          >
            {state.isSaving ? t('pages.admin.configuration.saving', 'Saving…') : saveText}
          </Button>
        </Box>
      ) : null}
      {guard.dialog}
      {dangerous.dialog}
    </>
  );
}
