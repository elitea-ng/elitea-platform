/**
 * The allowed hosts of a secret, in the read-only cell of the secrets table.
 * An empty list reads "Any host": the secret has no limit (issue 4105).
 */
import { memo } from 'react';

import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

export interface SecretHostsCellProps {
  readonly hosts: readonly string[];
}

export const SecretHostsCell = memo(function SecretHostsCell({ hosts }: SecretHostsCellProps) {
  if (hosts.length === 0) {
    return (
      <Typography variant="bodyMedium" noWrap sx={(theme) => ({ color: theme.vars.palette.role.textMuted })}>
        {t('entities.secret.table.anyHost', 'Any host')}
      </Typography>
    );
  }
  const text = hosts.join(', ');
  return (
    <Tooltip title={hosts.length > 1 ? hosts.join('\n') : ''} placement="top-start">
      <Typography variant="bodyMedium" noWrap data-testid="secret-allowed-hosts">
        {text}
      </Typography>
    </Tooltip>
  );
});
