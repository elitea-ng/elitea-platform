/**
 * The "Tools" tab of the admin model pricing page (#1238): the per-unit price
 * of every metered tool operation, editable in place.
 *
 * A tool operation is priced per request, credit or page, never per token, so
 * it is not a row of the model catalogue beside it. The gateway refuses an
 * operation with no price before it calls the provider, and a free operation
 * has an explicit $0, so the table states "no price" rather than hiding a
 * missing row.
 */
import type { ReactNode } from 'react';
import { useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DataTable, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import { ADMIN_ITEM } from './adminItemIds';
import { useAdminWritable } from './adminWriteAccess';
import { configFailureReason } from './api/adminConfigurationApi';
import {
  type MeteredPriceRow,
  priceText,
  useAdminMeteredPrices,
  useSaveAdminMeteredPrice,
} from './api/adminMeteredPricesApi';
import { meteredOperationLabel, meteredProviderLabel } from './meteredToolLabels';

/** The column's scale: NUMERIC(20,8). The server refuses a longer fraction. */
const PRICE_PATTERN = /^\d+(\.\d{1,8})?$/;

function unitHeading(unit: string): string {
  switch (unit) {
    case 'credit':
      return t('pages.admin.llmProxy.tools.perCredit', 'per credit');
    case 'page':
      return t('pages.admin.llmProxy.tools.perPage', 'per page');
    case 'second':
      return t('pages.admin.llmProxy.tools.perSecond', 'per second');
    default:
      return t('pages.admin.llmProxy.tools.perRequest', 'per request');
  }
}

/** The price input of a row with its Save: the draft stays here, so a row keeps what was typed. */
function PriceEditor({ row }: { readonly row: MeteredPriceRow }): ReactNode {
  const access = useAdminWritable(ADMIN_ITEM.toolPrices);
  const save = access.guard(useSaveAdminMeteredPrice());
  // The price stays a decimal string end to end: a JS number would print a
  // price below 1e-6 as "5e-7", which the server refuses.
  const stored = priceText(row.price_per_unit_usd);
  const [draft, setDraft] = useState(stored);
  const valid = PRICE_PATTERN.test(draft.trim());
  const changed = valid && priceText(draft) !== stored;

  return (
    <Box sx={{ display: 'flex', alignItems: 'flex-start', gap: 1 }}>
      <Box>
        <TextField
          size="small"
          value={draft}
          disabled={!access.writable}
          onChange={(event) => setDraft(event.target.value)}
          error={!valid}
          helperText={unitHeading(row.unit)}
          slotProps={{
            htmlInput: {
              inputMode: 'decimal',
              'aria-label': `${row.provider} ${row.operation} price`,
            },
          }}
        />
        {save.error != null ? (
          <Typography variant="bodySmall" color="error" sx={{ display: 'block' }}>
            {configFailureReason(save.error) ??
              t('pages.admin.llmProxy.tools.saveError', 'Failed to save the tool price.')}
          </Typography>
        ) : null}
      </Box>
      <Button
        size="small"
        disabled={!access.writable || !changed || save.isPending}
        onClick={() =>
          save.mutate({
            provider: row.provider,
            operation: row.operation,
            unit: row.unit,
            price_per_unit_usd: draft.trim(),
          })
        }
      >
        {t('pages.admin.llmProxy.tools.save', 'Save')}
      </Button>
    </Box>
  );
}

function priceColumns(): GridTableColumn<MeteredPriceRow>[] {
  return [
    {
      field: 'operation',
      label: t('pages.admin.llmProxy.tools.operation', 'Operation'),
      width: 'minmax(9rem, 1fr)',
      render: (row) => meteredOperationLabel(row.operation),
    },
    {
      field: 'provider',
      label: t('pages.admin.llmProxy.tools.provider', 'Provider'),
      width: 'minmax(8rem, 1fr)',
      hideBelow: 640,
      render: (row) => meteredProviderLabel(row.provider),
    },
    {
      field: 'price',
      label: t('pages.admin.llmProxy.tools.price', 'Price (USD)'),
      width: 'minmax(16rem, 1.6fr)',
      render: (row) => <PriceEditor row={row} />,
    },
    {
      field: 'source',
      label: t('pages.admin.llmProxy.tools.source', 'Source'),
      width: 'minmax(9rem, 1fr)',
      hideBelow: 900,
      render: (row) =>
        row.price_overridden ? (
          <StatusChip
            variant="chip"
            tone="info"
            label={t('pages.admin.llmProxy.tools.overridden', 'Set by an administrator')}
          />
        ) : (
          <StatusChip variant="chip" tone="neutral" label={t('pages.admin.llmProxy.tools.seeded', 'Default')} />
        ),
    },
  ];
}

export function LlmProxyToolPricesPanel(): ReactNode {
  const { data, error, isPending } = useAdminMeteredPrices();

  if (isPending) {
    return <LinearProgress aria-label={t('pages.admin.llmProxy.tools.loading', 'Loading tool prices')} />;
  }
  if (error != null) {
    return (
      <Alert severity="error" data-testid="metered-prices-error">
        {configFailureReason(error) ?? t('pages.admin.llmProxy.tools.loadError', 'The tool prices could not be read.')}
      </Alert>
    );
  }

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: '0.75rem' }}>
      <Typography variant="bodySmall" color="text.secondary">
        {t(
          'pages.admin.llmProxy.tools.description',
          'USD per unit for web search, web fetch and host lookups. These calls are billed to the same budgets as model calls. An operation without a price is refused before the provider is called; set 0 for a free one.',
        )}
      </Typography>
      {data.length === 0 ? (
        <Alert severity="warning" data-testid="metered-prices-empty">
          {t(
            'pages.admin.llmProxy.tools.empty',
            'No tool operation has a price, so every web and host tool call is refused.',
          )}
        </Alert>
      ) : (
        <DataTable
          label={t('pages.admin.llmProxy.tools.tableLabel', 'Tool prices')}
          columns={priceColumns()}
          rows={data}
          getRowKey={(row) => `${row.provider}/${row.operation}`}
          getRowTestId={(row) => `metered-price-${row.provider}-${row.operation}`}
          data-testid="metered-prices"
        />
      )}
    </Box>
  );
}
