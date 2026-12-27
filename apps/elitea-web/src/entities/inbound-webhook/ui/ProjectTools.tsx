import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Typography from '@mui/material/Typography';

import type { InboundWebhookGrantSettings } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';
import { SingleSelect } from '@/shared/ui/SingleSelect';

import type { OwnerChoice } from '../api/useManagerView';

export interface ProjectToolsProps {
  /** Present only for a person who manages the project's webhooks. */
  readonly settings: InboundWebhookGrantSettings | undefined;
  readonly owners: readonly OwnerChoice[];
  readonly ownerId: string;
  readonly busy: boolean;
  readonly onOwner: (id: string) => void;
  readonly onSwitch: (enable: boolean) => void;
  readonly onWithdrawAll: () => void;
}

const ALL = '';

/**
 * What only a manager of the project's webhooks gets: the owner filter, the
 * switch of "run without asking" for the project, and Withdraw all. The
 * switch and Withdraw all ask first; the server refuses anyone else.
 */
export function ProjectTools({ settings, owners, ownerId, busy, onOwner, onSwitch, onWithdrawAll }: ProjectToolsProps): ReactNode {
  return (
    <Box sx={{ display: 'flex', gap: 3, alignItems: 'center', flexWrap: 'wrap' }} data-testid="inbound-webhook-project-tools">
      <Box sx={{ minWidth: 240 }}>
        <SingleSelect
          id="inbound-webhook-owner-filter"
          label={t('entities.inboundWebhook.tools.owner', 'Owner')}
          value={ownerId}
          options={[{ value: ALL, label: t('entities.inboundWebhook.tools.allOwners', 'All owners') }, ...owners.map((owner) => ({ value: owner.id, label: owner.name }))]}
          onChange={onOwner}
        />
      </Box>
      {settings !== undefined && (
        <>
          <FormControlLabel
            control={<BaseSwitch checked={settings.project_enabled} disabled={busy || !settings.platform_allowed} onChange={(event) => onSwitch(event.target.checked)} />}
            label={t('entities.inboundWebhook.tools.switch', 'Allow run without asking in this project')}
          />
          {!settings.platform_allowed && (
            <Typography variant="bodySmall" color="role.textMuted" data-testid="inbound-webhook-platform-off">
              {t('entities.inboundWebhook.tools.platformOff', 'The platform administrator keeps this off for every project.')}
            </Typography>
          )}
          <BaseBtn variant="secondary" color="error" size="small" disabled={busy} onClick={onWithdrawAll} data-testid="inbound-webhook-withdraw-all">
            {t('entities.inboundWebhook.withdrawAll.confirm', 'Withdraw all')}
          </BaseBtn>
        </>
      )}
    </Box>
  );
}
