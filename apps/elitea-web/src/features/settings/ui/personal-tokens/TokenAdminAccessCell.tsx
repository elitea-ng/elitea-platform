/**
 * The administration access of a token in the list (ADR-0059 R1.3b).
 *
 * - `scoped`: the scopes, one per line.
 * - anything else, `none` included (and a backend that sends nothing): "None".
 *   The value `inherit` ended with ADR-0059 R4.2; a stale server that still
 *   sends it is shown as "None", which is what the token holds.
 */
import { memo } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import type { PersonalAccessToken } from '@/entities/token';

export interface TokenAdminAccessCellProps {
  readonly token: PersonalAccessToken;
}

export const TokenAdminAccessCell = memo(function TokenAdminAccessCell({ token }: TokenAdminAccessCellProps) {
  if (token.admin_access === 'scoped' && (token.admin_scopes?.length ?? 0) > 0) {
    return (
      <Box data-testid="token-admin-scopes-cell">
        {token.admin_scopes?.map((scope) => (
          <Typography
            key={scope}
            variant="bodySmall"
            color="text.secondary"
            component="div"
          >
            {scope}
          </Typography>
        ))}
      </Box>
    );
  }
  return (
    <Typography
      variant="bodyMedium"
      color="text.secondary"
    >
      {t('entities.token.table.adminNone', 'None')}
    </Typography>
  );
});
