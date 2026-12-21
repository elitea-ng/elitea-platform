/**
 * Admin › Models and spend › Models and pricing: the catalogue panel, under
 * the read-only guard of `models-pricing`:
 * save and clear-override are guarded, and Add a model price is disabled at
 * `read` (R3.4b, issue 2613).
 */
import { useDeferredValue, useMemo, useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { useAdminDeepLink } from './adminDeepLink';
import { ADMIN_ITEM } from './adminItemIds';
import { useAdminWritable } from './adminWriteAccess';
import { ModelCatalogueTable, UnpricedModelsAlert, UsageWindowSelect } from './LlmProxyModelsPanel';
import { MODEL_LIST_DEFAULTS, ModelListFilterBar, ModelsListPager, isNarrowed, modelPageQuery } from './LlmProxyModelsFilters';
import { LlmProxyPriceDialog } from './LlmProxyPriceDialog';
import { useAdminListUrlState } from './useAdminListUrlState';
import { configFailureReason } from './api/adminConfigurationApi';
import {
  useAdminLlmModels,
  useClearAdminLlmModelOverride,
  useSaveAdminLlmModelPrice,
  type LlmModelPriceDraft,
  type LlmModelRow,
  type UnpricedLlmModel,
} from './api/adminLlmProxyApi';
import type { UsageWindow } from './api/usageWindow';

/** What the price dialog is currently open on, if anything. */
interface PriceEditorState {
  readonly row: LlmModelRow | undefined;
  readonly unpriced: UnpricedLlmModel | undefined;
}

/**
 * The three ways the catalogue tab can be in trouble at once.
 *
 * Extracted so `ModelsTab` stays its own state machine rather than a stack of
 * conditionals — the same complexity-gate split `AdminMcpServersEditor` made for
 * `McpCatalogueAlerts`.
 *
 * Each renders the SERVER's own sentence where it gave one. On this surface the
 * refusals are specific and actionable ("a price cannot be negative", "an
 * override that prices nothing"), and collapsing them into a generic failure
 * would discard the only words that say what to change.
 */
function ModelCatalogueAlerts({
  readError,
  loadError,
  clearError,
  unpricedError,
}: {
  /** The reason the server attached to an otherwise-200 catalogue read. */
  readonly readError: string | undefined;
  readonly loadError: unknown;
  readonly clearError: unknown;
  /** Why the unpriced check could not run. */
  readonly unpricedError: string | undefined;
}) {
  return (
    <>
      {/* Stated explicitly, because an unpriced report that FAILED renders the
          same as one that found nothing — no alert at all — and "no unpriced
          models" is the reassuring reading an operator would take from it. */}
      {unpricedError !== undefined ? (
        <Alert severity="warning" data-testid="llm-proxy-unpriced-error">
          {t(
            'pages.admin.llmProxy.models.unpricedError',
            'The check for called-but-unpriced models could not be run, so this page cannot say whether any exist: {{reason}}',
            { reason: unpricedError },
          )}
        </Alert>
      ) : null}
      {readError !== undefined ? (
        <Alert severity="warning" data-testid="llm-proxy-models-error">
          {readError}
        </Alert>
      ) : null}

      {loadError != null ? (
        <Alert severity="warning" data-testid="llm-proxy-models-load-error">
          {configFailureReason(loadError) ??
            t('pages.admin.llmProxy.models.loadError', 'Failed to load the model catalogue.')}
        </Alert>
      ) : null}

      {clearError != null ? (
        <Alert severity="error" data-testid="llm-proxy-clear-error">
          {configFailureReason(clearError) ??
            t('pages.admin.llmProxy.models.clearError', 'Failed to resume the price sync.')}
        </Alert>
      ) : null}
    </>
  );
}

/**
 * The catalogue's three terminal states: loading, nothing to show, or a page of
 * rows (the pager under it says which page, so nothing here claims a cap).
 *
 * Extracted so ModelsTab stays under the complexity gate and remains its own
 * state machine rather than a chain of nested ternaries.
 */
function ModelCatalogueResults({
  isPending,
  items,
  searching,
  onEdit,
  onClearOverride,
}: {
  readonly isPending: boolean;
  readonly items: readonly LlmModelRow[];
  /** Whether a search term is active, which changes what "empty" means. */
  readonly searching: boolean;
  readonly onEdit: (row: LlmModelRow) => void;
  readonly onClearOverride: (row: LlmModelRow) => void;
}) {
  if (isPending) {
    return (
      <LinearProgress aria-label={t('pages.admin.llmProxy.models.loading', 'Loading models')} />
    );
  }

  if (items.length === 0) {
    // "No results for this search" and "the catalogue is empty" are different
    // facts, and the second is alarming while the first is routine. Conflating
    // them would tell an operator who mistyped a model name that their price
    // catalogue had vanished.
    return (
      <Typography variant="bodyMedium" color="text.secondary" data-testid="llm-proxy-models-empty">
        {searching
          ? t('pages.admin.llmProxy.models.noMatches', 'No models match that search.')
          : t(
              'pages.admin.llmProxy.models.empty',
              "The price catalogue is empty. It is normally filled by the automatic price sync; until it is, every recorded cost comes from the gateway's fallback rates rather than from real prices.",
            )}
      </Typography>
    );
  }

  return (
    <>
      <ModelCatalogueTable items={items} onEdit={onEdit} onClearOverride={onClearOverride} />
    </>
  );
}

/** Rows per page when the address names no size. */
const DEFAULT_PAGE_SIZE = 50;

/**
 * The Models tab.
 *
 * Extracted so the editor stays a tab shell and this stays the catalogue's own
 * state machine — the split the complexity gate forced on the MCP editor, for
 * the same reason.
 */
export function ModelsTab() {
  // `usageWindow`, not `window`: the latter would shadow the DOM global for the
  // whole of this function.
  const [usageWindow, setUsageWindow] = useState<UsageWindow>('24h');
  // The search, the filters, the page and its size live in the address too.
  const list = useAdminListUrlState(MODEL_LIST_DEFAULTS, DEFAULT_PAGE_SIZE);
  const { filters, setFilter } = list;
  // A hit of the command palette opens the catalogue already searched (issue
  // 4202). On mount the list has read the address itself, page included. While
  // the page is open the hit starts a new search: a filter left from the last
  // one could hide the very model that was chosen.
  useAdminDeepLink(
    ({ q }) => {
      if (q !== '') list.setFilters({ ...MODEL_LIST_DEFAULTS, q });
    },
    { onMount: false },
  );
  const [editor, setEditor] = useState<PriceEditorState | undefined>(undefined);

  // The search term reaches the SERVER, because the catalogue is capped there:
  // filtering only what was already returned would silently exclude every model
  // past the cap, which is the failure the cap itself has to avoid.
  const deferredSearch = useDeferredValue(filters.q);
  const { data, isPending, error } = useAdminLlmModels(usageWindow, deferredSearch, {
    page: modelPageQuery(list),
  });
  const access = useAdminWritable(ADMIN_ITEM.modelsPricing);
  const savePrice = access.guard(useSaveAdminLlmModelPrice());
  const clearOverride = access.guard(useClearAdminLlmModelOverride());

  const items = data?.items ?? [];
  const unpriced = data?.unpriced ?? [];

  // The server's own sentence when it gave one. These refusals are specific
  // ("a price cannot be negative"), and a generic "failed to save" would discard
  // the only words that say what to change.
  const saveError = useMemo(
    () =>
      savePrice.error != null
        ? (configFailureReason(savePrice.error) ??
          t('pages.admin.llmProxy.models.saveError', 'Failed to save the model price.'))
        : undefined,
    [savePrice.error],
  );

  const onSave = (draft: LlmModelPriceDraft) => {
    savePrice.mutate(draft, { onSuccess: () => setEditor(undefined) });
  };

  // Closing DISCARDS the previous failure. `savePrice.error` survives until the
  // next mutate(), so without this a refusal from one row ("a price cannot be
  // negative") would still be sitting at the top of the dialog when the operator
  // opened a different row — an error about a save that is not the one in front
  // of them.
  const onCloseEditor = () => {
    setEditor(undefined);
    savePrice.reset();
  };

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: '1rem' }}>
      <Typography variant="bodySmall" color="text.secondary">
        {t(
          'pages.admin.llmProxy.models.intro',
          'Every billed request is costed against this catalogue. A model with no row here is not refused: text requests are billed at a rate the gateway invents, and audio requests are billed at nothing.',
        )}
      </Typography>

      <Box
        sx={{
          display: 'flex',
          gap: '1rem',
          alignItems: 'center',
          flexWrap: 'wrap',
        }}
      >
        <UsageWindowSelect
          usageWindow={usageWindow}
          onChange={(next) => {
            setUsageWindow(next);
            // "Used in this window" counts another set now.
            list.setOffset(0);
          }}
        />
        <TextField
          size="small"
          label={t('pages.admin.llmProxy.models.search', 'Search models')}
          value={filters.q}
          onChange={(event) => setFilter('q', event.target.value)}
          sx={{ minWidth: '16rem' }}
          slotProps={{ htmlInput: { 'data-testid': 'llm-proxy-search' } }}
        />
        <Button
          variant="elitea" color="primary"
          size="small"
          disabled={!access.writable}
          onClick={() => setEditor({ row: undefined, unpriced: undefined })}
          data-testid="llm-proxy-add-price"
        >
          {t('pages.admin.llmProxy.models.add', 'Add a model price')}
        </Button>
        <ModelListFilterBar filters={filters} providers={data?.providers ?? []} onChange={setFilter} />
      </Box>

      <ModelCatalogueAlerts
        readError={data?.error}
        loadError={error}
        clearError={clearOverride.error}
        unpricedError={data?.unpriced_error}
      />

      <UnpricedModelsAlert
        unpriced={unpriced}
        onPrice={(model) => setEditor({ row: undefined, unpriced: model })}
      />

      <ModelCatalogueResults
        isPending={isPending}
        items={items}
        searching={isNarrowed(filters, deferredSearch)}
        onEdit={(row) => setEditor({ row, unpriced: undefined })}
        onClearOverride={(row) => clearOverride.mutate(row.id)}
      />

      <ModelsListPager list={list} data={data} />

      <LlmProxyPriceDialog
        open={editor !== undefined}
        row={editor?.row}
        unpriced={editor?.unpriced}
        saving={savePrice.isPending}
        error={saveError}
        onClose={onCloseEditor}
        onSave={onSave}
      />
    </Box>
  );
}
