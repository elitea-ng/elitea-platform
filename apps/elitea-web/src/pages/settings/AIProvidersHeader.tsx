import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import MuiLink from '@mui/material/Link';
import { Link } from '@tanstack/react-router';

import { aiConfigurationFeature } from '@/features/settings';
import { t } from '@/shared/i18n';
import { PageHeader } from '@/shared/ui/page-frame';

const { RequestModelConnection } = aiConfigurationFeature;

export interface AIProvidersHeaderProps {
  readonly projectId: string;
  readonly checking: boolean;
  /** The caller may re-check connections (the server asks for the right to edit configurations) and there is something to check. */
  readonly canCheck: boolean;
  /** The server has said what the caller may do: until then neither "Add" nor the request is offered. */
  readonly rightsKnown: boolean;
  /** Why "Add" is off, when it is. */
  readonly addReason: string | undefined;
  readonly onCheck: () => void;
  readonly onAdd: () => void;
}

/**
 * The title, one line about the page with the link to the connection details, and the actions: one primary button,
 * the connection check for those who may, and the request for a model only for those who cannot add one themselves.
 */
export function AIProvidersHeader({ projectId, checking, canCheck, rightsKnown, addReason, onCheck, onAdd }: AIProvidersHeaderProps): ReactNode {
  return (
    <PageHeader
      title={t('ai-configuration.title', 'AI Providers')}
      subtitle={
        <>
          {t('ai-providers.subtitle', 'Connect the services your AI runs on, add their models and choose the defaults.')}{' '}
          <MuiLink component={Link} to="/settings/project-general" hash="connection" data-testid="how-to-call" sx={{ color: 'role.primaryText' }}>
            {t('ai-providers.howTo.button', 'How to call this project')}
          </MuiLink>
        </>
      }
      actions={
        <Box sx={{ display: 'flex', gap: 1, flexWrap: 'wrap', alignItems: 'center' }}>
          {!rightsKnown || addReason === undefined ? null : <RequestModelConnection projectId={projectId} />}
          {canCheck ? (
            <Button variant="outlined" data-testid="check-connections" disabled={checking} onClick={onCheck}>
              {checking ? t('ai-configuration.health.checkingAll', 'Checking connections...') : t('ai-configuration.health.checkAll', 'Check connections')}
            </Button>
          ) : null}
          {rightsKnown && addReason === undefined ? (
            <Button variant="contained" data-testid="add-open" onClick={onAdd}>
              {t('ai-providers.add.button', 'Add provider or model')}
            </Button>
          ) : null}
        </Box>
      }
    />
  );
}
