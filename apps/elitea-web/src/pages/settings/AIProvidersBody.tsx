import { useEffect, useMemo, useRef, useState, type ComponentProps, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { aiConfigurationFeature } from '@/features/settings';
import { t } from '@/shared/i18n';
import { EmptyState } from '@/shared/ui/empty-state';

import type { PageActions } from './useAIProvidersActions';

const { ProviderDefaults, ProviderList, ProviderToolbar, countByPurpose, groupByProvider } = aiConfigurationFeature;

type Purpose = ComponentProps<typeof ProviderToolbar>['purpose'];
type ProviderPageData = ReturnType<typeof aiConfigurationFeature.useProviderPage>;

export interface AIProvidersBodyProps {
  readonly data: ProviderPageData;
  readonly actions: PageActions;
  /** The id of the row that was just saved: its provider opens and the row scrolls into view. */
  readonly revealId: string | undefined;
  /** Opens the add dialog on its model part; absent when the caller may not add. */
  readonly onAddModel?: (() => void) | undefined;
}

/** Scrolls the row that was just saved into view once the list is drawn. */
function useRevealRow(revealId: string | undefined): React.RefObject<HTMLDivElement | null> {
  const ref = useRef<HTMLDivElement | null>(null);
  useEffect(() => {
    if (revealId === undefined) return;
    const row = ref.current?.querySelector(`[data-configuration-id="${revealId}"]`);
    if (row instanceof HTMLElement && typeof row.scrollIntoView === 'function') row.scrollIntoView({ block: 'center' });
  }, [revealId]);
  return ref;
}

/** The defaults and, under them, the searchable list of providers with their models. */
export function AIProvidersBody({ data, actions, revealId, onAddModel }: AIProvidersBodyProps): ReactNode {
  const { page, connections } = data;
  const [query, setQuery] = useState('');
  const [purpose, setPurpose] = useState<Purpose>('all');
  const groups = useMemo(() => groupByProvider(page, { query, purpose }), [page, query, purpose]);
  const counts = useMemo(() => countByPurpose(page.models), [page.models]);
  const listRef = useRevealRow(revealId);
  return (
    <>
      <ProviderDefaults models={data.models} canEdit={data.canEdit} errors={data.defaults.saveErrors} onChange={data.defaults.handleDefaultChange} onAddModel={onAddModel} />
      <Box component="section" aria-labelledby="ai-providers-list-title" sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }} ref={listRef}>
        <Typography variant="headingSmall" component="h2" id="ai-providers-list-title" sx={{ color: 'role.text' }}>
          {t('ai-providers.list.title', 'Providers and models')}
        </Typography>
        <ProviderToolbar
          query={query}
          purpose={purpose}
          counts={counts}
          onQuery={setQuery}
          onPurpose={setPurpose}
          onClear={() => {
            setQuery('');
            setPurpose('all');
          }}
        />
        {groups.length === 0 ? (
          <EmptyState
            title={t('ai-providers.list.noMatch', 'Nothing matches')}
            description={t('ai-providers.list.noMatchText', 'Try another word, or clear the filters.')}
            data-testid="ai-providers-no-match"
          />
        ) : (
          <ProviderList
            groups={groups}
            actions={actions}
            canSetDefault={data.canEdit}
            checkingId={connections.revalidatingId}
            revealId={revealId}
            filtered={query.trim() !== '' || purpose !== 'all'}
          />
        )}
      </Box>
    </>
  );
}
