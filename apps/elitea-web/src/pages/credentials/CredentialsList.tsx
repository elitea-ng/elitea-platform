/**
 * pages/credentials/CredentialsList.tsx — the credentials list page body:
 * its toolbar (the count, the search in the route's `query`, the Filters
 * button and "+ New credential"), the grid with pagination, and the type
 * filter as the Filters tab of the shell's side panel. Per credential: an
 * owner icon, display name, scope, and connection-status indicator. Ported
 * from `apps/elitea-ui/src/pages/Credentials/CredentialsList.jsx`.
 * Manifest COPY-467, ACT-039 (batch connection test on load).
 *
 * DISCLOSED SCOPE REDUCTION (see this unit's final report): the baseline's
 * `CardList` (pagination chrome, `TeamMates`/`AuthorInformation` right-rail
 * widgets) has no confirmed `shared/ui`/`widgets` equivalent yet — this
 * renders a plain row list plus a "Load more" button instead, and drops
 * the author/teammates panel entirely (cross-domain, out of this unit's
 * ownership fence). The baseline's "redirect to create-credential when a
 * private project has zero credentials" effect is also dropped — that is
 * a NAVIGATION side effect this page cannot itself trigger without a
 * router (see `CreateCredential.tsx`/`EditCredential.tsx`'s doc comments
 * for the same router-injection pattern used throughout this unit). The
 * type filter is derived from the CURRENTLY LOADED page
 * (`generateCredentialTagList`) — now the union of every page loaded so far —
 * not the full project catalogue the baseline's `useListCredentialTypesQuery`-backed panel shows — a real,
 * disclosed narrowing (a type present only on a later page won't appear
 * as a filter chip until that page loads), traded for one fewer cross-page
 * request and a `useConfigurationsList`-only data path.
 */
import { useEffect, useMemo, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { credentialDisplayName, credentialScope, providerDisplayName, sortCredentialsPinnedFirst } from '@/entities/credential';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { EntityCardList, EntityEmptyState, entityTypeIcon, type EntityListItem } from '@/shared/ui/EntityCardList';
import { combineSx } from '@/shared/ui/lib/combineSx';
import { PageToolbar, pageBodySx, pageSx, useListSearchQuery } from '@/widgets/page-header';

import { ConfigurationLists, generateCredentialTagList, normalizeCredentialPage, useCredentialValidation } from '@/features/credentials';

import { CredentialsTypesPanel } from './CredentialsTypesPanel';

const PAGE_SIZE = 20;

/** `EliteaApiError`'s 403 case, the same test `pages/settings/Secrets.tsx` applies. */
function isForbiddenError(error: unknown): boolean {
  if (!(error instanceof EliteaApiError)) return false;
  const { failure } = error;
  return (failure.kind === 'http' || failure.kind === 'auth') && failure.status === 403;
}

export interface CredentialsListProps {
  readonly projectId: string;
  readonly onSelectCredential: (id: string) => void;
  readonly onCreateNew: () => void;
}

interface ListStatusProps {
  readonly isLoading: boolean;
  readonly isError: boolean;
  readonly error: unknown;
}

/**
 * The one line the list shows while it is loading, or when the request
 * failed.
 *
 * A FAILED LIST IS NOT AN EMPTY LIST. Without the error branch a 403 or a 500
 * fell through to "You have no credentials.". The screen told the user their
 * project was empty when the request never returned a list at all. Observed on
 * a live deployment: the credentials screen read as empty while
 * GET /api/v2/configurations/configurations/1 answered 403 on every attempt.
 * The genuinely-empty case is now the grid's own illustrated empty state
 * (`EntityEmptyState`), which is why this component no longer has a
 * zero-rows branch at all.
 *
 * Split out of `CredentialsList` so the page component stays inside the §3.5
 * complexity budget.
 */
function ListStatus({ isLoading, isError, error }: ListStatusProps): ReactNode {
  if (isLoading) {
    return <Typography variant="bodyMedium">{t('credentials.list.loading', 'Loading…')}</Typography>;
  }
  if (isError) {
    return (
      <Typography
        variant="bodyMedium"
        role="alert"
        sx={(theme: Theme) => ({ color: theme.vars.palette.role.danger })}
      >
        {isForbiddenError(error)
          ? t('credentials.list.forbidden', 'You do not have permission to read the credentials of this project.')
          : t('credentials.list.loadFailed', 'The credentials could not be loaded.')}
      </Typography>
    );
  }
  return null;
}

export function CredentialsList({ projectId, onSelectCredential, onCreateNew }: CredentialsListProps): ReactNode {
  const query = useListSearchQuery();
  const [selectedTypes, setSelectedTypes] = useState<readonly string[]>([]);
  const { batchValidateCredentials, getCredentialStatus } = useCredentialValidation();

  // One query per (project, search, type filter): a new search or filter starts
  // its own list at the first page, and "Load more" ADDS the next page to the
  // ones shown (#3778).
  const list = ConfigurationLists.useInfinite({
    projectId,
    pageSize: PAGE_SIZE,
    section: 'credentials',
    ...(selectedTypes.length > 0 ? { type: selectedTypes } : {}),
    includeShared: true,
    params: { query },
  });

  const pages = useMemo(() => (list.data?.pages ?? []).map(normalizeCredentialPage), [list.data]);
  const allRows = useMemo(() => {
    const seen = new Set<string>();
    const rows = pages.flatMap((page) => [...page.items, ...(page.shared?.items ?? [])]).filter((row) => {
      if (seen.has(row.id)) return false;
      seen.add(row.id);
      return true;
    });
    return sortCredentialsPinnedFirst(rows);
  }, [pages]);

  const tagList = useMemo(() => generateCredentialTagList(allRows), [allRows]);

  // The card's bottom row carries the credential's TYPE where an agent card
  // carries its tags — the shape the production reference shows ("S3 api
  // credentials" next to the owner avatar). `credentialScope`/the connection
  // status stay on the row's tooltip rather than the card face, which the
  // baseline's own `Card.jsx` has no slot for.
  const cards = useMemo<EntityListItem[]>(
    () =>
      allRows.map((row) => ({
        id: row.id,
        name: credentialDisplayName(row),
        description: `${credentialScope(row)} · ${getCredentialStatus(row.id)}`,
        icon: entityTypeIcon('credential'),
        tags: [{ id: row.type, name: providerDisplayName(row.type) }],
        typeLabel: providerDisplayName(row.type),
        onClick: () => {
          onSelectCredential(row.id);
        },
      })),
    [allRows, getCredentialStatus, onSelectCredential],
  );

  useEffect(() => {
    if (allRows.length === 0) return;
    void batchValidateCredentials(
      allRows.map((row) => ({ projectId: row.projectId ?? projectId, credentialId: row.id, credentialType: row.type, data: row.data ?? {} })),
    );
  }, [allRows, batchValidateCredentials, projectId]);

  // A failed LATER page leaves the cards already loaded on screen (the error shows beside Load more); only a failed first page replaces the grid.
  const firstPageFailed = list.isError && list.data === undefined;
  const total = pages[0]?.total ?? 0;
  const hasMore = list.hasNextPage;

  const toggleType = (type: string): void => {
    setSelectedTypes((prev) => (prev.includes(type) ? prev.filter((t2) => t2 !== type) : [...prev, type]));
  };

  return (
    <Box sx={pageSx}>
      <PageToolbar
        summary={t('pages.credentials.count', '{{count}} credentials', { count: total })}
        search={{ placeholder: t('credentials.list.search', 'Search credentials'), 'data-testid': 'credentials-search-input' }}
        filters={{ activeCount: selectedTypes.length }}
        primaryAction={{ label: t('credentials.list.create', 'New credential'), testId: 'credentials-create', onClick: onCreateNew }}
      />
      <Box sx={combineSx(pageBodySx, statusGutterSx)}>
        {(list.isLoading || firstPageFailed) && (
          <ListStatus
            isLoading={list.isLoading}
            isError={firstPageFailed}
            error={list.error}
          />
        )}
        {!list.isLoading && !firstPageFailed && (
          <EntityCardList
            items={cards}
            emptyState={
              <EntityEmptyState
                art="credentials"
                title={query === '' ? t('credentials.list.empty', 'No credentials yet') : t('credentials.list.nothingFound', 'Nothing found.')}
                description={t(
                  'credentials.list.emptyDescription',
                  'Create your first credential to get started. Credentials hold the provider keys your agents, toolkits and models authenticate with.',
                )}
                onCreateClick={onCreateNew}
                createLabel={t('credentials.list.create', 'New credential')}
              />
            }
          />
        )}
        {list.isFetchNextPageError && (
          <Typography variant="bodyMedium" role="alert" sx={(theme: Theme) => ({ color: theme.vars.palette.role.danger, textAlign: 'center' })}>
            {t('credentials.list.loadMoreFailed', 'The next credentials could not be loaded. Select Load more to try again.')}
          </Typography>
        )}
        {hasMore && (
          <BaseBtn
            variant="secondary"
            disabled={list.isFetchingNextPage}
            onClick={() => {
              void list.fetchNextPage();
            }}
            sx={loadMoreSx}
          >
            {t('credentials.list.loadMore', 'Load more')}
          </BaseBtn>
        )}
      </Box>
      <CredentialsTypesPanel
        tagList={tagList}
        selectedTypes={selectedTypes}
        onToggleType={toggleType}
        onClearTypes={() => setSelectedTypes([])}
        isLoading={list.isLoading}
      />
    </Box>
  );
}

/** The status line sits in the toolbar's gutter, like the grid under it. */
const statusGutterSx: SxProps<Theme> = (theme: Theme) => ({ '& > p': { paddingInline: theme.spacing(3), paddingTop: theme.spacing(2) } });
const loadMoreSx: SxProps<Theme> = { alignSelf: 'center', marginBottom: '1.5rem' };
