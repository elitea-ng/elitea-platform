/**
 * The small marks of the AI Providers page: a model's status with the next
 * step when it is broken, where the model comes from, and its capabilities.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { StatusChip, type StatusTone } from '@/shared/ui/status-chip';

import { capabilityKeyLabel, type ModelRow, type Origin, type ProviderRow, type RowStatus } from '../../lib/ai-configuration/providerModel';

const STATUS_TONE: Record<RowStatus, StatusTone> = {
  ready: 'success',
  checking: 'neutral',
  failed: 'danger',
  unusable: 'danger',
  unchecked: 'neutral',
};

function statusLabel(status: RowStatus): string {
  switch (status) {
    case 'ready':
      return t('ai-providers.status.ready', 'Ready');
    case 'checking':
      return t('ai-providers.status.checking', 'Checking...');
    case 'failed':
      return t('ai-providers.status.failed', 'Connection failed');
    case 'unusable':
      return t('ai-providers.status.unusable', 'Not usable');
    case 'unchecked':
      return t('ai-providers.status.notChecked', 'Not checked yet');
  }
}

/** What to do about a broken row: the same words whether or not the caller can edit it. */
type StatusRow = Pick<ModelRow | ProviderRow, 'id' | 'status' | 'statusMessage' | 'editable' | 'origin'>;

function nextStepOf(row: StatusRow): string | undefined {
  if (row.status !== 'failed' && row.status !== 'unusable') return undefined;
  if (row.editable) return t('ai-providers.status.fixHere', 'Open it and check the key and the address, then check again.');
  if (row.origin === 'own') return t('ai-providers.status.fixAskAdmin', 'Ask a project admin to fix the connection.');
  return t('ai-providers.status.fixAskOwner', 'It is defined in another project. Ask the people who manage it to fix the connection.');
}

/** `compact` keeps the word and drops the sentence: the provider above already says it. */
export function ModelStatus({ row, compact = false }: { readonly row: StatusRow; readonly compact?: boolean }): ReactNode {
  const step = compact ? undefined : nextStepOf(row);
  return (
    <Box sx={{ minWidth: 0 }} data-testid={`model-status-${row.id}`} data-status={row.status}>
      <StatusChip variant="text" tone={STATUS_TONE[row.status]} label={statusLabel(row.status)} />
      {step === undefined ? null : (
        <Tooltip title={row.statusMessage ?? ''} placement="bottom-start" disableHoverListener={row.statusMessage === undefined}>
          <Typography variant="bodySmall" sx={{ color: 'role.textMuted', display: 'block' }}>
            {row.statusMessage === undefined ? step : `${row.statusMessage} ${step}`}
          </Typography>
        </Tooltip>
      )}
    </Box>
  );
}

export function originLabel(origin: Origin): string {
  switch (origin) {
    case 'own':
      return t('ai-providers.origin.own', 'This project');
    case 'shared':
      return t('ai-providers.origin.shared', 'Shared');
    case 'platform':
      return t('ai-providers.origin.platform', 'Platform');
  }
}

export function originHint(origin: Origin): string {
  switch (origin) {
    case 'own':
      return t('ai-providers.origin.ownHint', 'Defined in this project. Its admins can change it.');
    case 'shared':
      return t('ai-providers.origin.sharedHint', 'Shared with this project by another project. Change it where it is defined.');
    case 'platform':
      return t('ai-providers.origin.platformHint', 'Provided by the platform for every project. Only platform admins can change it.');
  }
}

export function OriginTag({ origin }: { readonly origin: Origin }): ReactNode {
  return (
    <Tooltip title={originHint(origin)} placement="top">
      <Chip
        size="small"
        variant="outlined"
        label={originLabel(origin)}
        data-origin={origin}
        sx={{ color: 'role.text', borderColor: 'role.border', flexShrink: 0, maxWidth: '100%' }}
      />
    </Tooltip>
  );
}

const KNOWN_CAPABILITIES = ['chat_completion', 'reasoning', 'vision', 'function_calling', 'embedding', 'embeddings'] as const;

function capabilityLabel(key: string): string {
  switch (key) {
    case 'chat_completion':
      return t('ai-providers.capability.chat', 'Chat');
    case 'reasoning':
      return t('ai-providers.capability.reasoning', 'Reasoning');
    case 'vision':
      return t('ai-providers.capability.vision', 'Vision');
    case 'function_calling':
      return t('ai-providers.capability.tools', 'Tool calling');
    case 'embedding':
    case 'embeddings':
      return t('ai-providers.capability.embeddings', 'Embeddings');
    default:
      return capabilityKeyLabel(key);
  }
}

/** Known capabilities first, in a fixed order; unknown ones follow, so a capability the server adds shows up unchanged. */
function orderedCapabilities(keys: readonly string[]): string[] {
  const known = KNOWN_CAPABILITIES.filter((key) => keys.includes(key));
  return [...new Set([...known, ...keys])];
}

export function CapabilityChips({ keys }: { readonly keys: readonly string[] }): ReactNode {
  if (keys.length === 0) {
    return (
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {t('ai-providers.capability.none', 'Not declared')}
      </Typography>
    );
  }
  return (
    <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 0.5 }}>
      {orderedCapabilities(keys).map((key) => (
        <Chip key={key} size="small" label={capabilityLabel(key)} sx={{ color: 'role.text', backgroundColor: 'role.surface' }} />
      ))}
    </Box>
  );
}
