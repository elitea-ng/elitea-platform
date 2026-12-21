/**
 * The filters of the Models and pricing list beside the search box: the
 * provider dropdown and the three toggles. They narrow the catalogue on the
 * server, so the total and the pages the pager shows are the filtered ones.
 */
import FormControlLabel from '@mui/material/FormControlLabel';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';

import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';

import { AdminPager } from './AdminPager';
import type { LlmModelCatalogue } from './api/adminLlmProxyApi';
import type { LlmModelPageQuery } from './api/llmModelCatalogueQuery';
import { USAGE_WINDOWS, type UsageWindow } from './api/usageWindow';
import { useClampOffset, type AdminListUrlState } from './useAdminListUrlState';

/** The list's filters; the keys are the address parameters. */
export type ModelListFilters = {
  /** Whose requests the usage columns and `used` count. */
  readonly window: UsageWindow;
  readonly q: string;
  readonly provider: string;
  readonly used: boolean;
  readonly overridden: boolean;
  readonly unpriced: boolean;
};

export const MODEL_LIST_DEFAULTS: ModelListFilters = {
  window: '24h',
  q: '',
  provider: '',
  used: false,
  overridden: false,
  unpriced: false,
};

export const MODEL_LIST_VALUES = { window: USAGE_WINDOWS } as const;

/** The toggles, each with its literal `t()` call so the catalogue sync finds the key. */
function toggleLabel(key: 'used' | 'overridden' | 'unpriced'): string {
  switch (key) {
    case 'used':
      return t('pages.admin.llmProxy.models.filter.used', 'Used in this window');
    case 'overridden':
      return t('pages.admin.llmProxy.models.filter.overridden', 'Price overridden');
    case 'unpriced':
      return t('pages.admin.llmProxy.models.filter.unpriced', 'No price');
  }
}

const TOGGLE_KEYS = ['used', 'overridden', 'unpriced'] as const;

export function ModelListFilterBar({
  filters,
  providers,
  onChange,
}: {
  readonly filters: ModelListFilters;
  /** Every provider the catalogue holds. */
  readonly providers: readonly string[];
  readonly onChange: <K extends keyof ModelListFilters>(key: K, value: ModelListFilters[K]) => void;
}) {
  // The chosen provider stays selectable while the list of providers is still
  // loading (or a link named one the catalogue lacks), so the control never
  // shows a value it cannot display.
  const options = filters.provider !== '' && !providers.includes(filters.provider)
    ? [filters.provider, ...providers]
    : providers;
  return (
    <>
      <TextField
        select
        size="small"
        label={t('pages.admin.llmProxy.models.filter.provider', 'Provider')}
        value={filters.provider}
        onChange={(event) => onChange('provider', event.target.value)}
        sx={{ minWidth: '12rem' }}
        slotProps={{
          htmlInput: { 'data-testid': 'llm-proxy-provider' },
          // "All providers" is the empty value, so the label must not wait for one: it would lie over the text.
          inputLabel: { shrink: true },
          select: { displayEmpty: true },
        }}
      >
        <MenuItem value="">{t('pages.admin.llmProxy.models.filter.allProviders', 'All providers')}</MenuItem>
        {options.map((name) => (
          <MenuItem key={name} value={name}>{name}</MenuItem>
        ))}
      </TextField>
      {TOGGLE_KEYS.map((key) => (
        <FormControlLabel
          key={key}
          data-admin-filter="true"
          label={toggleLabel(key)}
          control={
            <BaseCheckbox
              checked={filters[key]}
              onChange={(event) => onChange(key, event.target.checked)}
            />
          }
        />
      ))}
    </>
  );
}

/** Whether any search or filter narrows the catalogue; an empty page then means "no match", not "empty catalogue". */
export function isNarrowed(filters: ModelListFilters, search: string): boolean {
  return search !== '' || filters.provider !== '' || filters.used || filters.overridden || filters.unpriced;
}

/** The server's page and filters for the state of the list. */
export function modelPageQuery(
  { filters, offset, pageSize }: Pick<AdminListUrlState<ModelListFilters>, 'filters' | 'offset' | 'pageSize'>,
): LlmModelPageQuery {
  return {
    limit: pageSize,
    offset,
    provider: filters.provider,
    usedOnly: filters.used,
    overriddenOnly: filters.overridden,
    unpricedOnly: filters.unpriced,
  };
}

/**
 * The pager under the catalogue. It also steps back to the last page that
 * exists when the page the list is on has emptied (see `useClampOffset`).
 */
export function ModelsListPager({
  list,
  data,
}: {
  readonly list: AdminListUrlState<ModelListFilters>;
  readonly data: LlmModelCatalogue | undefined;
}) {
  const shown = data?.items.length ?? 0;
  const total = data?.total ?? 0;
  // A read that failed has no rows either: that is not a page past the end.
  useClampOffset(
    data !== undefined && data.error === undefined,
    { offset: list.offset, pageSize: list.pageSize, shown, total },
    list.setOffset,
  );
  return (
    <AdminPager
      offset={list.offset}
      pageSize={list.pageSize}
      shown={shown}
      total={total}
      onOffset={list.setOffset}
      onPageSize={list.setPageSize}
      testId="llm-proxy-models-pager"
    />
  );
}
