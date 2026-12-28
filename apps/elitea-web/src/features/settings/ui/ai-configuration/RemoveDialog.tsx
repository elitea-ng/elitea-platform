/**
 * The confirmation before a model or a provider is removed. It says what goes
 * with it and what else depends on it, from the facts the page holds, and shows
 * the server's own words when it refuses.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DeleteEntityModal } from '@/shared/ui/DeleteEntityModal';

import { modelRemovalImpact, providerRemovalImpact, type ModelRow, type ProviderGroup } from '../../lib/ai-configuration/providerModel';

import { purposeLabel } from './ModelsTable';

export type RemoveTarget =
  | { readonly kind: 'model'; readonly row: ModelRow }
  | { readonly kind: 'provider'; readonly group: ProviderGroup };

export interface RemoveDialogProps {
  readonly target: RemoveTarget | undefined;
  readonly confirming: boolean;
  readonly error: string | undefined;
  readonly onConfirm: () => void;
  readonly onClose: () => void;
}

function modelFacts(row: ModelRow): string[] {
  const impact = modelRemovalImpact(row);
  const facts = [t('ai-providers.remove.byName', 'Agents and chats that use this model by name stop working with it.')];
  if (impact.isDefault) {
    facts.push(t('ai-providers.remove.isDefault', 'It is the default for {{purpose}}. No default is chosen until you pick another.', { purpose: purposeLabel(row.purpose) }));
  }
  if (impact.isTier) facts.push(t('ai-providers.remove.isTier', 'It is a high-tier or low-tier choice for chat.'));
  if (impact.isOnlyOfPurpose) {
    facts.push(t('ai-providers.remove.onlyOne', 'It is the only model for {{purpose}}. Nothing else can do this work until you add another.', { purpose: purposeLabel(row.purpose) }));
  }
  return facts;
}

function providerFacts(group: ProviderGroup): string[] {
  const impact = providerRemovalImpact(group);
  if (impact.models === 0) return [t('ai-providers.remove.providerEmpty', 'No model uses this provider.')];
  const facts = [
    t('ai-providers.remove.providerModels', 'Models that use it stop working: {{names}}.', { names: group.models.map((model) => model.name).join(', ') }),
  ];
  if (impact.defaults > 0) facts.push(t('ai-providers.remove.providerDefaults', 'Defaults among them: {{count}}. No default is chosen for them until you pick others.', { count: impact.defaults }));
  return facts;
}

export function RemoveDialog({ target, confirming, error, onConfirm, onClose }: RemoveDialogProps): ReactNode {
  if (target === undefined) return null;
  const name = target.kind === 'model' ? target.row.name : (target.group.provider?.name ?? '');
  const facts = target.kind === 'model' ? modelFacts(target.row) : providerFacts(target.group);
  return (
    <DeleteEntityModal
      open
      name={name}
      onClose={onClose}
      onConfirm={onConfirm}
      confirming={confirming}
      {...(error === undefined ? {} : { errorMessage: error })}
      copy={{
        title: target.kind === 'model' ? t('ai-providers.remove.modelTitle', 'Remove model?') : t('ai-providers.remove.providerTitle', 'Remove provider?'),
        textContent: t('ai-providers.remove.text', 'This removes '),
        confirmText: t('ai-providers.remove.confirm', 'Remove'),
      }}
      content={{
        extra: (
          <Box component="ul" sx={{ margin: 0, paddingInlineStart: 3, display: 'flex', flexDirection: 'column', gap: 0.5 }} data-testid="remove-impact">
            {facts.map((fact) => (
              <Typography key={fact} component="li" variant="bodySmall" sx={{ color: 'role.text' }}>
                {fact}
              </Typography>
            ))}
          </Box>
        ),
      }}
      data-testid="remove-dialog"
    />
  );
}
