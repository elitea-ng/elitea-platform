/**
 * Console › Configuration › LLM Proxy — the model catalogue.
 *
 * Bifrost's Model Catalog and Pricing Overrides, over this platform's own
 * tables: `gateway.gateway_models` for the prices and `gateway.llm_usage_events`
 * for the traffic beside them.
 *
 * ## The unpriced list is the point of the screen
 *
 * A (provider, model) pair that was CALLED and has no catalogue row is charged
 * at a figure nobody chose. For a token model the gateway falls back to a prefix
 * table and then to a flat invented rate, so the call IS billed and IS counted —
 * the number is simply wrong. For audio it is billed at nothing at all, because
 * a per-second rate is never fabricated, so no ceiling can stop it.
 *
 * Neither errors and neither warns anywhere else, and both call for the same
 * action: add a row. So the list is rendered first, above the catalogue it is
 * missing from.
 *
 * ## Usage is shown next to price because neither is actionable alone
 *
 * A missing price on a model nobody calls is a triviality; the same gap on the
 * most-called model of the week is an ongoing billing fault. The window selector
 * exists to let an operator tell those apart.
 */
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import SyncOutlinedIcon from '@mui/icons-material/SyncOutlined';

import { t } from '@/shared/i18n';
import { DataTable, RowActions, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { useAdminWriteControl, viewOnlyReason } from './adminWriteAccess';
import { type LlmModelRow, type UnpricedLlmModel } from './api/adminLlmProxyApi';
import { USAGE_WINDOWS, type UsageWindow } from './api/usageWindow';
import { monoFontFamily } from '@/shared/brand/typeScale';

/**
 * Renders a price, distinguishing "no rate" from zero.
 *
 * Formatted rather than interpolated raw: these are NUMERIC(20,8), and a small
 * per-1M rate such as 0.00000075 stringifies to "7.5e-7", which reads as
 * corrupt next to a column of ordinary decimals. Trailing zeros are trimmed so
 * a plain 1.25 does not render as 1.25000000.
 */
function priceLabel(value: number | null): string {
  if (value === null) return '—';
  return `$${value.toFixed(8).replace(/\.?0+$/, '')}`;
}

/**
 * Renders a cost with a fixed precision, so a column of them lines up.
 *
 * A non-zero value below the displayed precision renders as "<$0.0001" rather
 * than "$0.0000". This screen exists to separate a model that billed something
 * from one that billed NOTHING — an uncatalogued audio model bills zero and no
 * budget can stop it — and rounding a real sub-cent spend to the same string as
 * a true zero hides exactly that distinction.
 */
function costLabel(value: number): string {
  if (value > 0 && value < 0.0001) return '<$0.0001';
  return `$${value.toFixed(4)}`;
}

/**
 * The called-but-uncatalogued report.
 *
 * Rendered as an error rather than a table section: each row is a model being
 * served for free right now, and the count is usually zero, so an operator who
 * sees this block at all needs to act on it.
 */
export function UnpricedModelsAlert({
  unpriced,
  onPrice,
}: {
  readonly unpriced: readonly UnpricedLlmModel[];
  readonly onPrice: (model: UnpricedLlmModel) => void;
}) {
  const viewOnly = useAdminWriteControl().disabled;
  if (unpriced.length === 0) return null;
  return (
    <Alert severity="warning" data-testid="llm-proxy-unpriced">
      <Typography variant="bodyMedium" sx={{ fontWeight: 600, marginBottom: '0.25rem' }}>
        {t(
          'pages.admin.llmProxy.models.unpricedTitle',
          '{{count}} model(s) were called with no price in the catalogue',
          { count: unpriced.length },
        )}
      </Typography>
      <Typography variant="bodySmall" sx={{ marginBottom: '0.5rem' }}>
        {t(
          'pages.admin.llmProxy.models.unpricedBody',
          'Text requests to these models are billed at a fallback rate the gateway invents, so the recorded spend is wrong. Audio requests are billed at nothing, so no budget limit can stop them.',
        )}
      </Typography>
      <Box sx={{ display: 'flex', flexDirection: 'column', gap: '0.25rem' }}>
        {unpriced.map((model) => (
          <Box
            key={`${model.provider}:${model.model_name}`}
            sx={{
              display: 'flex',
              alignItems: 'center',
              gap: '0.5rem',
              flexWrap: 'wrap',
            }}
          >
            <Typography variant="bodySmall" sx={{ fontFamily: monoFontFamily }}>
              {model.provider} / {model.model_name}
            </Typography>
            <Typography variant="bodySmall" color="text.secondary">
              {t('pages.admin.llmProxy.models.unpricedUsage', '{{requests}} request(s)', {
                requests: model.requests,
              })}
            </Typography>
            <Button variant="elitea" color="tertiary" size="small" disabled={viewOnly} onClick={() => onPrice(model)}>
              {t('pages.admin.llmProxy.models.setPrice', 'Set a price')}
            </Button>
          </Box>
        ))}
      </Box>
    </Alert>
  );
}

function modelColumns(
  viewOnly: boolean,
  onEdit: (row: LlmModelRow) => void,
  onClearOverride: (row: LlmModelRow) => void,
): GridTableColumn<LlmModelRow>[] {
  return [
    {
      field: 'provider',
      label: t('pages.admin.llmProxy.models.column.provider', 'Provider'),
      width: 'minmax(7rem, 0.8fr)',
      render: (row) => row.provider,
    },
    {
      field: 'model',
      label: t('pages.admin.llmProxy.models.column.model', 'Model'),
      width: 'minmax(10rem, 1.6fr)',
      render: (row) => (
        <Typography component="span" variant="bodyMedium" sx={{ fontFamily: monoFontFamily }}>
          {row.model_name}
        </Typography>
      ),
    },
    {
      field: 'input',
      label: t('pages.admin.llmProxy.models.column.input', 'Input / 1M'),
      width: '8rem',
      align: 'right',
      hideBelow: 760,
      render: (row) => priceLabel(row.input_cost_per_1m_tokens),
    },
    {
      field: 'output',
      label: t('pages.admin.llmProxy.models.column.output', 'Output / 1M'),
      width: '8rem',
      align: 'right',
      hideBelow: 760,
      render: (row) => priceLabel(row.output_cost_per_1m_tokens),
    },
    {
      field: 'requests',
      label: t('pages.admin.llmProxy.models.column.requests', 'Requests'),
      width: '7rem',
      align: 'right',
      hideBelow: 900,
      render: (row) => String(row.requests),
    },
    {
      field: 'cost',
      label: t('pages.admin.llmProxy.models.column.cost', 'Cost'),
      width: '7rem',
      align: 'right',
      render: (row) => costLabel(row.cost_usd),
    },
    {
      field: 'source',
      label: t('pages.admin.llmProxy.models.column.source', 'Price source'),
      width: 'minmax(7rem, 1fr)',
      hideBelow: 1000,
      // An overridden row is labelled as such, because the label is the only
      // thing on screen that says the automatic sync has stopped updating it.
      render: (row) =>
        row.price_overridden ? (
          <span
            title={
              row.price_overridden_by !== undefined && row.price_overridden_by !== ''
                ? t('pages.admin.llmProxy.models.overriddenBy', 'Set by {{who}}', { who: row.price_overridden_by })
                : undefined
            }
          >
            <StatusChip variant="chip" tone="warning" label={t('pages.admin.llmProxy.models.overridden', 'Override')} />
          </span>
        ) : row.source !== undefined && row.source !== '' ? (
          row.source
        ) : (
          '—'
        ),
    },
    {
      field: 'actions',
      label: t('pages.admin.llmProxy.models.column.actions', 'Actions'),
      width: '6rem',
      align: 'right',
      render: (row) => (
        <RowActions
          rowName={`${row.provider} ${row.model_name}`}
          actions={[
            { kind: 'edit', disabled: viewOnly, disabledReason: viewOnlyReason(viewOnly), onClick: () => onEdit(row) },
            ...(row.price_overridden
              ? [
                  {
                    kind: 'custom' as const,
                    label: t('pages.admin.llmProxy.models.clear', 'Resume sync'),
                    icon: <SyncOutlinedIcon fontSize="small" />,
                    disabled: viewOnly,
                    onClick: () => onClearOverride(row),
                  },
                ]
              : []),
          ]}
        />
      ),
    },
  ];
}

/** The catalogue table. */
export function ModelCatalogueTable({
  items,
  onEdit,
  onClearOverride,
}: {
  readonly items: readonly LlmModelRow[];
  readonly onEdit: (row: LlmModelRow) => void;
  readonly onClearOverride: (row: LlmModelRow) => void;
}) {
  const viewOnly = useAdminWriteControl().disabled;
  return (
    <DataTable
      label={t('pages.admin.llmProxy.models.tableLabel', 'Model catalogue')}
      columns={modelColumns(viewOnly, onEdit, onClearOverride)}
      rows={items}
      getRowKey={(row) => String(row.id)}
      data-testid="llm-proxy-models-table"
    />
  );
}

/** The window selector above the table. */
export function UsageWindowSelect({
  usageWindow,
  onChange,
}: {
  // Named `usageWindow`, not `window`: the latter shadows the DOM global inside
  // this function, so a later edit reaching for `window.matchMedia` or
  // `window.location` here would silently be reading a string like '24h'.
  readonly usageWindow: UsageWindow;
  readonly onChange: (next: UsageWindow) => void;
}) {
  return (
    <TextField
      select
      size="small"
      label={t('pages.admin.llmProxy.models.window', 'Usage window')}
      value={usageWindow}
      onChange={(event) => onChange(event.target.value as UsageWindow)}
      sx={{ minWidth: '10rem' }}
      slotProps={{ htmlInput: { 'data-testid': 'llm-proxy-window' } }}
    >
      {USAGE_WINDOWS.map((value) => (
        <MenuItem key={value} value={value}>
          {value}
        </MenuItem>
      ))}
    </TextField>
  );
}
