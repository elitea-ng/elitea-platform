import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';

import { Link } from '@tanstack/react-router';

import { aiConfigurationFeature } from '@/features/settings';
import { t } from '@/shared/i18n';
import { PageHeader } from '@/shared/ui/page-frame';

const { RequestModelConnection } = aiConfigurationFeature;

export interface AIProvidersHeaderProps {
  readonly projectId: string;
  readonly checking: boolean;
  readonly canCheck: boolean;
  /** Why "Add" is off, when it is. */
  readonly addReason: string | undefined;
  readonly onCheck: () => void;
  readonly onAdd: () => void;
}

/** The title, one line about the page, and the four things a person does from the top of it. */
export function AIProvidersHeader({ projectId, checking, canCheck, addReason, onCheck, onAdd }: AIProvidersHeaderProps): ReactNode {
  return (
    <PageHeader
      title={t('ai-configuration.title', 'AI Providers')}
      subtitle={t('ai-providers.subtitle', 'Connect the services your AI runs on, add their models and choose the defaults.')}
      actions={
        <Box sx={{ display: 'flex', gap: 1, flexWrap: 'wrap', alignItems: 'center' }}>
          <Button variant="text" component={Link} to="/settings/project-general" hash="connection" data-testid="how-to-call">
            {t('ai-providers.howTo.button', 'How to call this project')}
          </Button>
          <RequestModelConnection projectId={projectId} />
          <Button variant="outlined" data-testid="check-connections" disabled={checking || !canCheck} onClick={onCheck}>
            {checking ? t('ai-configuration.health.checkingAll', 'Checking connections...') : t('ai-configuration.health.checkAll', 'Check connections')}
          </Button>
          <Button variant="contained" data-testid="add-open" disabled={addReason !== undefined} title={addReason} onClick={onAdd}>
            {t('ai-providers.add.button', 'Add provider or model')}
          </Button>
        </Box>
      }
    />
  );
}
