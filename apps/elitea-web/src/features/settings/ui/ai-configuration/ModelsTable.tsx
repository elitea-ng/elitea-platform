/**
 * The models of one provider: a unified console table. Name, purpose, what
 * the model can do, where it comes from, whether it works, and the actions
 * that make sense for it. A row the caller cannot change says why instead of
 * hiding its buttons.
 */
import { useMemo, type ReactNode } from 'react';

import RefreshIcon from '@mui/icons-material/Refresh';
import StarBorderIcon from '@mui/icons-material/StarBorder';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { StatusChip } from '@/shared/ui/status-chip';
import { DataTable, RowActions, type GridTableColumn, type RowAction } from '@/shared/ui/grid-table';

import type { ModelRow, Purpose } from '../../lib/ai-configuration/providerModel';

import type { PageActions } from './providerActions';
import { CapabilityChips, ModelStatus, OriginTag, originHint, originLabel } from './ProviderStatus';

export function purposeLabel(purpose: Purpose): string {
  switch (purpose) {
    case 'llm':
      return t('ai-providers.purpose.llm', 'Chat');
    case 'embedding':
      return t('ai-providers.purpose.embedding', 'Embeddings');
    case 'image_generation':
      return t('ai-providers.purpose.image', 'Image generation');
    case 'asr':
      return t('ai-providers.purpose.asr', 'Speech recognition');
    case 'tts':
      return t('ai-providers.purpose.tts', 'Text to speech');
  }
}

export interface ModelsTableProps {
  readonly providerKey: string;
  readonly providerName: string;
  readonly rows: readonly ModelRow[];
  readonly actions: PageActions;
  /** The caller may change defaults (the project right to edit configurations). */
  readonly canSetDefault: boolean;
  readonly checkingId: string | undefined;
  /** The provider above is broken and says so: its models keep the word and drop the sentence. */
  readonly quiet?: boolean;
}

function readOnlyReason(row: ModelRow): string {
  return row.readOnlyReason === 'permission'
    ? t('ai-providers.readOnly.permission', 'You need the right to edit configurations in this project.')
    : originHint(row.origin);
}

const TIER_HIGH = 'high';
const TIER_LOW = 'low';

const DEFAULTABLE: readonly Purpose[] = ['llm', 'embedding', 'image_generation', 'asr', 'tts'];

function actionsOf(row: ModelRow, handlers: PageActions, canSetDefault: boolean, checking: boolean): RowAction[] {
  const list: RowAction[] = [];
  if (row.editable) {
    list.push({ kind: 'edit', onClick: () => handlers.editModel(row), 'data-testid': `model-edit-${row.id}` });
    list.push({
      kind: 'custom',
      label: t('ai-providers.action.check', 'Check connection'),
      icon: <RefreshIcon fontSize="small" />,
      disabled: checking,
      onClick: () => handlers.check(row.id),
      'data-testid': `configuration-revalidate-${row.id}`,
    });
  } else if (row.readOnlyReason === 'origin') {
    // Someone with the right who meets a row of another project is told why it stays as it is.
    list.push({ kind: 'edit', onClick: () => undefined, disabled: true, disabledReason: readOnlyReason(row), 'data-testid': `model-edit-${row.id}` });
  }
  if (canSetDefault && DEFAULTABLE.includes(row.purpose) && !row.isDefault) {
    list.push({
      kind: 'custom',
      label: t('ai-providers.action.setDefault', 'Set as default'),
      icon: <StarBorderIcon fontSize="small" />,
      disabled: row.modelName === '' || row.status === 'unusable',
      onClick: () => handlers.setDefault(row),
      'data-testid': `model-default-${row.id}`,
    });
  }
  if (row.editable) {
    const locked = row.onlyOfPurpose && row.purpose === 'embedding';
    list.push({
      kind: 'delete',
      onClick: () => handlers.removeModel(row),
      disabled: locked,
      ...(locked ? { disabledReason: t('ai-providers.remove.lastEmbedding', 'This is the only embedding model. Indexing and search need one: add another first.') } : {}),
      'data-testid': `model-remove-${row.id}`,
    });
  }
  return list;
}

function NameCell({ row }: { readonly row: ModelRow }): ReactNode {
  const [high, low] = [row.tiers.includes(TIER_HIGH), row.tiers.includes(TIER_LOW)];
  return (
    <Box sx={{ minWidth: 0 }}>
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0, flexWrap: 'wrap' }}>
        <Typography variant="labelMedium" sx={{ color: 'role.text', overflow: 'hidden', textOverflow: 'ellipsis' }}>
          {row.name}
        </Typography>
        {row.isDefault ? <StatusChip variant="chip" tone="success" label={t('ai-providers.badge.default', 'Default')} /> : null}
        {high ? <StatusChip variant="chip" tone="neutral" label={t('ai-providers.badge.high', 'High-tier')} /> : null}
        {low ? <StatusChip variant="chip" tone="neutral" label={t('ai-providers.badge.low', 'Low-tier')} /> : null}
      </Box>
      {/* The columns "Used for" and "Comes from" drop out of a narrow table; the two facts move under the name. */}
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted', display: 'none', '@container provider (max-width: 900px)': { display: 'block' } }}>
        {`${purposeLabel(row.purpose)} · ${originLabel(row.origin)}`}
      </Typography>
      {row.shadowedBy === undefined ? null : (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted', display: 'block' }} data-testid={`model-shadowed-${row.id}`}>
          {row.shadowedBy.shared
            ? t('ai-providers.shadowed.platform', 'Not used in this project. {{name}} of the platform holds this name instead.', { name: row.shadowedBy.name })
            : t('ai-providers.shadowed.own', 'Not used in this project. {{name}} holds this name instead.', { name: row.shadowedBy.name })}
        </Typography>
      )}
      {row.modelName !== '' && row.modelName !== row.name ? (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted', display: 'block' }}>
          {row.modelName}
        </Typography>
      ) : null}
    </Box>
  );
}

export function ModelsTable({ providerKey, providerName, rows, actions, canSetDefault, checkingId, quiet = false }: ModelsTableProps): ReactNode {
  const withActions = rows.some((row) => actionsOf(row, actions, canSetDefault, false).length > 0);
  const columns = useMemo<GridTableColumn<ModelRow>[]>(
    () => [
      { field: 'name', label: t('ai-providers.column.model', 'Model'), width: '2.2fr', render: (row) => <NameCell row={row} /> },
      { field: 'purpose', label: t('ai-providers.column.purpose', 'Used for'), width: '1.1fr', hideBelow: 900, render: (row) => purposeLabel(row.purpose) },
      {
        field: 'capabilities',
        label: t('ai-providers.column.capabilities', 'Can do'),
        width: '1.6fr',
        hideBelow: 1100,
        render: (row) => <CapabilityChips keys={row.capabilities} />,
      },
      { field: 'origin', label: t('ai-providers.column.origin', 'Comes from'), width: '1fr', hideBelow: 900, render: (row) => <OriginTag origin={row.origin} /> },
      { field: 'status', label: t('ai-providers.column.status', 'Status'), width: '1.8fr', hideBelow: 640, render: (row) => <ModelStatus row={row} compact={quiet} /> },
      {
        field: 'actions',
        label: t('ai-providers.column.actions', 'Actions'),
        width: '11rem',
        align: 'right',
        render: (row) => (
          <RowActions rowName={row.name} actions={actionsOf(row, actions, canSetDefault, checkingId === row.id)} data-testid={`model-actions-${row.id}`} />
        ),
      },
    ],
    [actions, canSetDefault, checkingId, quiet],
  );
  const visible = withActions ? columns : columns.filter((column) => column.field !== 'actions');

  return (
    <DataTable
      label={t('ai-providers.table.label', 'Models of {{provider}}', { provider: providerName })}
      columns={visible}
      rows={rows}
      getRowKey={(row) => row.id}
      getRowData={(row) => ({ 'data-configuration-id': row.id })}
      data-testid={`models-table-${providerKey}`}
    />
  );
}
