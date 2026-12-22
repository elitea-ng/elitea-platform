/**
 * The token value cell: the display form the server sends, and a "Legacy format" badge on a token in the older
 * signed format (issue 2961).
 *
 * A deployment refuses that format by default (`ELITEA_PAT_LEGACY_FORMAT=reject`, the default since issue 4192) and
 * can allow it again. The badge tells the owner which keys to replace. A token from an older backend, which sends
 * no `format`, shows no badge: nothing says what it is.
 */
import Box from '@mui/material/Box';
import Tooltip from '@mui/material/Tooltip';

import { t } from '@/shared/i18n';
import { maskedTokenValue, type PersonalAccessToken } from '@/entities/token';
import { AttentionIcon } from '@/shared/ui/icons/attention-icon';
import { StatusChip } from '@/shared/ui/status-chip';

const cellSx = { display: 'flex', alignItems: 'center', gap: 1, minWidth: 0 } as const;

export function TokenValueCell({ token }: { readonly token: PersonalAccessToken }) {
  const value = maskedTokenValue(token);
  if (token.format !== 'legacy') return <>{value}</>;
  return (
    <Box sx={cellSx}>
      <span>{value}</span>
      <Tooltip
        title={t(
          'entities.token.table.legacyFormatHint',
          'This token uses the older format. Create a new token and delete this one: a later release no longer accepts the older format.',
        )}
      >
        <span>
          <StatusChip
            variant="chip"
            tone="warning"
            icon={<AttentionIcon />}
            label={t('entities.token.table.legacyFormat', 'Legacy format')}
            data-testid="token-legacy-format"
          />
        </span>
      </Tooltip>
    </Box>
  );
}
