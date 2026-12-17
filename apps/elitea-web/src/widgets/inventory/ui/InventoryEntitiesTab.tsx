/**
 * The Entities tab (#3971): the paged, sortable list, its facets, and the
 * detail pane of the open entity.
 *
 * Everything it shows comes from the URL (the caller parses it): a facet, a
 * sort or a page change is a URL change, so Back walks back through them and
 * a copied link opens the same page. A revision that moves between two pages
 * is not mixed in silently: "Graph updated" offers a Refresh that starts
 * again at page 1.
 */
import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import type { InventoryEntity } from '@/entities/inventory';
import {
  EntityDetail,
  EntityList,
  GraphFilters,
  type EntityDetailView,
  type EntityRowActions,
  type GraphBrowserView,
  type GraphFacets,
  type GraphFilter,
  type GraphPaging,
} from '@/features/inventory-browser';
import { t } from '@/shared/i18n';
import { BannerMessage } from '@/shared/ui/BannerMessage';
import { BaseBtn } from '@/shared/ui/BaseBtn';

const layoutSx: SxProps<Theme> = {
  display: 'grid',
  gridTemplateColumns: { xs: '1fr', md: 'minmax(0, 2fr) minmax(0, 1fr)' },
  gap: 3,
  alignItems: 'start',
};
const noticeSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1, mb: 1 };

export interface InventoryEntitiesTabProps {
  readonly filter: GraphFilter;
  readonly paging: GraphPaging;
  readonly browser: GraphBrowserView;
  readonly facets: GraphFacets;
  readonly detail: EntityDetailView;
  readonly selectedId: string | null;
  readonly onFilter: (filter: GraphFilter) => void;
  readonly onPaging: (paging: GraphPaging) => void;
  readonly onSelect: (id: string) => void;
  readonly actions: EntityRowActions;
  /** "Graph updated" → read page 1 again. */
  readonly onRestart: () => void;
}

export function InventoryEntitiesTab({
  filter,
  paging,
  browser,
  facets,
  detail,
  selectedId,
  onFilter,
  onPaging,
  onSelect,
  actions,
  onRestart,
}: InventoryEntitiesTabProps): React.JSX.Element {
  return (
    <Box sx={layoutSx} data-testid="inventory-entities-tab">
      <Box>
        <GraphFilters
          filter={filter}
          types={facets.types}
          layers={facets.layers}
          sources={facets.sources}
          onChange={onFilter}
        />
        {browser.revisionChanged ? (
          <Box sx={noticeSx} data-testid="inventory-graph-updated">
            <BannerMessage
              variant="info"
              message={t('inventory.entities.updated', 'Graph updated: the pages you are reading changed.')}
            />
            <BaseBtn variant="secondary" size="small" data-testid="inventory-graph-updated-refresh" onClick={onRestart}>
              {t('inventory.entities.refresh', 'Refresh')}
            </BaseBtn>
          </Box>
        ) : null}
        <EntityList
          entities={browser.entities}
          total={browser.total}
          paging={paging}
          sort={filter.sort}
          selectedId={selectedId}
          isPending={browser.isPending}
          error={browser.error}
          onSelect={(entity: InventoryEntity) => {
            onSelect(entity.id);
          }}
          onPaging={onPaging}
          onSort={(sort) => {
            onFilter({ ...filter, sort });
          }}
          actions={actions}
        />
      </Box>
      <EntityDetail
        entity={detail.entity}
        neighbours={detail.neighbours}
        isPending={detail.isPending}
        error={detail.error}
        onOpenNeighbour={onSelect}
      />
    </Box>
  );
}
