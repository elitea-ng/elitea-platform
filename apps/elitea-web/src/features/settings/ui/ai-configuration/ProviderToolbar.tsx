/** Search over providers and models, and a filter by purpose. */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';

import { t } from '@/shared/i18n';
import { FilterBar } from '@/shared/ui/filter-bar';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';

import { PURPOSES, type Purpose } from '../../lib/ai-configuration/providerModel';

import { purposeLabel } from './ModelsTable';

export interface ProviderToolbarProps {
  readonly query: string;
  readonly purpose: Purpose | 'all';
  readonly counts: Readonly<Record<Purpose, number>>;
  readonly onQuery: (query: string) => void;
  readonly onPurpose: (purpose: Purpose | 'all') => void;
  readonly onClear: () => void;
}

export function ProviderToolbar({ query, purpose, counts, onQuery, onPurpose, onClear }: ProviderToolbarProps): ReactNode {
  const filtering = query.trim() !== '' || purpose !== 'all';
  return (
    <FilterBar
      aria-label={t('ai-providers.filter.label', 'Search and filter providers and models')}
      clear={filtering ? { onClear } : undefined}
      data-testid="provider-toolbar"
    >
      <SimpleSearchBar
        value={query}
        onChange={onQuery}
        debounceMs={0}
        placeholder={t('ai-providers.filter.search', 'Search providers and models')}
        aria-label={t('ai-providers.filter.search', 'Search providers and models')}
        sx={{ width: 280 }}
        data-testid="provider-search"
      />
      <Box sx={{ display: 'flex', gap: 1, flexWrap: 'wrap' }}>
        {PURPOSES.filter((item) => counts[item] > 0).map((item) => (
          <Chip
            key={item}
            clickable
            size="small"
            color={purpose === item ? 'primary' : 'default'}
            variant={purpose === item ? 'filled' : 'outlined'}
            aria-pressed={purpose === item}
            label={`${purposeLabel(item)} (${counts[item]})`}
            onClick={() => onPurpose(purpose === item ? 'all' : item)}
            data-testid={`filter-purpose-${item}`}
          />
        ))}
      </Box>
    </FilterBar>
  );
}
