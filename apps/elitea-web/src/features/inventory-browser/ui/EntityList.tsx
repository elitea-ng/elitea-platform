/**
 * One page of the entities a filter matched, and which one is open.
 *
 * THE SELECTED ROW IS THE ONE THE DETAIL PANE SHOWS, not merely the one that
 * was clicked. The two are different after a filter changes: the open entity
 * may not be in the new list, and a list that highlighted a click instead of
 * the open entity would show nothing selected while the pane still described
 * something. So the caller owns the selection and passes it in.
 *
 * A PAGE, NOT A CAP (#3971). Until #3970 the read tools had no offset, so
 * this list showed the first 200 rows and nothing said there were more. The
 * engine now pages every list and reports the total, so the footer says
 * "1–50 of 3,412" and walks the rest. The sortable columns are the orders the
 * engine sorts by — name, type and degree — and each one has a single
 * direction (name and type ascending, degree most-connected first), which the
 * header's `aria-sort` reports.
 */
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import TablePagination from '@mui/material/TablePagination';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';
import AccountTreeOutlinedIcon from '@mui/icons-material/AccountTreeOutlined';
import QuestionAnswerOutlinedIcon from '@mui/icons-material/QuestionAnswerOutlined';

import type { InventoryEntity } from '@/entities/inventory';
import { t } from '@/shared/i18n';
import { BannerMessage } from '@/shared/ui/BannerMessage';
import {
  GridTable,
  GridTableBody,
  GridTableHeader,
  GridTableRow,
  type GridTableColumn,
  type GridTableSort,
} from '@/shared/ui/grid-table';
import { NoResultsMessage } from '@/shared/ui/NoResultsMessage';

import { GRAPH_PAGE_SIZES, type GraphPaging, type GraphSort } from '../model/useGraphBrowser';

const wrapSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', minWidth: 0 };
const scrollSx: SxProps<Theme> = { overflowX: 'auto' };
const actionsSx: SxProps<Theme> = { display: 'flex', whiteSpace: 'nowrap' };

/** What a row offers beside opening it. */
export interface EntityRowActions {
  /** Pre-fill the Ask input with a question naming the entity. */
  readonly onAsk: (entity: InventoryEntity) => void;
  /** Seed the graph canvas from the entity. */
  readonly onOpenInGraph: (entity: InventoryEntity) => void;
}

export interface EntityListProps {
  readonly entities: readonly InventoryEntity[];
  /** The matches before the page was cut; null when the engine did not report it. */
  readonly total: number | null;
  readonly paging: GraphPaging;
  readonly sort: GraphSort;
  readonly selectedId: string | null;
  readonly isPending: boolean;
  readonly error: string | null;
  readonly onSelect: (entity: InventoryEntity) => void;
  readonly onPaging: (paging: GraphPaging) => void;
  readonly onSort: (sort: GraphSort) => void;
  readonly actions?: EntityRowActions;
}

interface Column {
  readonly field: 'name' | 'type' | 'layer' | 'source' | 'degree' | 'file';
  /** The engine order this column sorts by, if it sorts. */
  readonly sort?: Exclude<GraphSort, '' | 'score'>;
  readonly label: () => string;
}

const COLUMNS: readonly Column[] = [
  { field: 'name', sort: 'name', label: () => t('inventory.entities.name', 'Name') },
  { field: 'type', sort: 'type', label: () => t('inventory.graph.type', 'Type') },
  { field: 'layer', label: () => t('inventory.graph.layer', 'Layer') },
  { field: 'source', label: () => t('inventory.graph.source', 'Source') },
  { field: 'degree', sort: 'degree', label: () => t('inventory.entities.degree', 'Edges') },
  { field: 'file', label: () => t('inventory.entities.file', 'File') },
];

/** The engine sorts degree most-connected first and the rest ascending. */
function directionOf(sort: GraphSort): 'asc' | 'desc' {
  return sort === 'degree' ? 'desc' : 'asc';
}

function cellText(entity: InventoryEntity, field: Column['field']): string {
  switch (field) {
    case 'name':
      return entity.name;
    case 'type':
      return entity.type;
    case 'layer':
      return entity.layer;
    case 'source':
      return entity.sourceToolkit;
    case 'degree':
      return entity.degree === undefined ? '' : entity.degree.toLocaleString();
    case 'file':
      return entity.filePath;
  }
}

export function EntityList(props: EntityListProps): React.JSX.Element {
  const { entities, isPending, error } = props;

  if (isPending) {
    return (
      <Typography variant="bodyMedium" data-testid="inventory-entities-pending">
        {t('inventory.graph.loading', 'Reading the graph…')}
      </Typography>
    );
  }

  if (error !== null) {
    return (
      <Box data-testid="inventory-entities-error">
        <BannerMessage variant="error" message={error} />
      </Box>
    );
  }

  if (entities.length === 0) {
    // "No entity matches this filter" and "this graph is empty" are the same
    // screen and different facts. The description names the filter as the thing
    // to change, because a user on an empty graph has already been told to
    // ingest one by the Sources tab.
    return (
      <Box data-testid="inventory-entities-empty">
        <NoResultsMessage
          title={t('inventory.graph.emptyTitle', 'No entities')}
          description={t(
            'inventory.graph.empty',
            'Nothing in this graph matches the current filter. Clear it, or ingest a source first.',
          )}
        />
      </Box>
    );
  }

  return <EntityTable {...props} />;
}

/** A column is shown when it is the name, or when at least one row on the page fills it. */
function visibleColumns(entities: readonly InventoryEntity[]): readonly Column[] {
  return COLUMNS.filter(
    (column) => column.field === 'name' || entities.some((entity) => cellText(entity, column.field) !== ''),
  );
}

/** The table columns: the visible fields, then the row actions when offered. */
/** Layer and Type hold single long words ("infrastructure"): their columns keep room for the whole word. */
function widthOf(field: Column['field']): string {
  if (field === 'name' || field === 'file') return '2fr';
  return field === 'layer' || field === 'type' ? 'minmax(9.5rem, 1fr)' : '1fr';
}

function tableColumns(
  columns: readonly Column[],
  actions: EntityRowActions | undefined,
): readonly GridTableColumn<InventoryEntity>[] {
  const fields: GridTableColumn<InventoryEntity>[] = columns.map((column) => ({
    field: column.field,
    label: column.label(),
    sortable: column.sort !== undefined,
    width: widthOf(column.field),
    ...(column.field === 'degree' ? { align: 'right' as const } : {}),
    render: (entity: InventoryEntity) => cellText(entity, column.field),
  }));
  if (actions === undefined) return fields;
  return [
    ...fields,
    {
      field: 'actions',
      label: t('inventory.entities.actions', 'Actions'),
      width: '6rem',
      align: 'right',
      render: (entity: InventoryEntity) => <RowActions entity={entity} actions={actions} />,
    },
  ];
}

/** The CSS grid template the header and the rows share. */
function template(columns: readonly GridTableColumn<InventoryEntity>[]): string {
  return columns
    .map((column) =>
      column.width === '2fr' || column.width === '1fr' ? `minmax(0, ${column.width})` : (column.width ?? '1fr'),
    )
    .join(' ');
}

/** The header's sort: the active column and its one direction. */
function headerSort(sort: GraphSort): GridTableSort | undefined {
  const column = COLUMNS.find((entry) => entry.sort !== undefined && entry.sort === sort);
  return column === undefined ? undefined : { field: column.field, direction: directionOf(sort) };
}

function EntityTable({
  entities,
  total,
  paging,
  sort,
  selectedId,
  onSelect,
  onPaging,
  onSort,
  actions,
}: EntityListProps): React.JSX.Element {
  const columns = tableColumns(visibleColumns(entities), actions);
  const gridTemplateColumns = template(columns);
  // Without a reported total the pager still walks forward while pages come
  // back full: -1 is MUI's "unknown count".
  const count = total ?? -1;
  return (
    <Box sx={wrapSx}>
      <Box sx={scrollSx}>
        <GridTable data-testid="inventory-entity-list">
          <GridTableHeader
            columns={columns}
            gridTemplateColumns={gridTemplateColumns}
            sort={headerSort(sort)}
            testIdPrefix="inventory-entities"
            onSort={(field) => {
              const next = COLUMNS.find((column) => column.field === field)?.sort ?? '';
              // A second click on the active column returns to the tool's own
              // order: the engine has one direction per order, so there is no
              // "reverse" to toggle to.
              onSort(next === sort ? '' : next);
            }}
          />
          <GridTableBody>
            {entities.map((entity) => (
              <GridTableRow
                key={entity.id}
                row={entity}
                columns={columns}
                gridTemplateColumns={gridTemplateColumns}
                selected={entity.id === selectedId}
                rowKey={entity.id}
                data-testid="inventory-entity-row"
                onClick={() => {
                  onSelect(entity);
                }}
              />
            ))}
          </GridTableBody>
        </GridTable>
      </Box>
      <TablePagination
        component="div"
        data-testid="inventory-entity-pagination"
        count={count}
        page={Math.max(0, paging.page - 1)}
        rowsPerPage={paging.size}
        rowsPerPageOptions={[...GRAPH_PAGE_SIZES]}
        labelRowsPerPage={t('inventory.entities.rowsPerPage', 'Rows per page')}
        labelDisplayedRows={({ from, to, count: all }) =>
          all === -1
            ? t('inventory.entities.rangeUnknown', '{{from}}–{{to}}', {
                from: from.toLocaleString(),
                to: to.toLocaleString(),
              })
            : t('inventory.entities.range', '{{from}}–{{to}} of {{total}}', {
                from: from.toLocaleString(),
                to: to.toLocaleString(),
                total: all.toLocaleString(),
              })
        }
        slotProps={{
          actions: {
            previousButton: { 'aria-label': t('inventory.entities.previousPage', 'Previous page') },
            nextButton: { 'aria-label': t('inventory.entities.nextPage', 'Next page') },
          },
        }}
        onPageChange={(_event, page) => {
          onPaging({ page: page + 1, size: paging.size });
        }}
        onRowsPerPageChange={(event) => {
          onPaging({ page: 1, size: Number(event.target.value) });
        }}
      />
    </Box>
  );
}

function RowActions({
  entity,
  actions,
}: {
  readonly entity: InventoryEntity;
  readonly actions: EntityRowActions;
}): React.JSX.Element {
  const ask = t('inventory.entities.askAbout', 'Ask about {{name}}', { name: entity.name });
  const graph = t('inventory.entities.openInGraph', 'Open {{name}} in the graph', { name: entity.name });
  return (
    <Box sx={actionsSx}>
      <Tooltip title={ask}>
        <IconButton
          size="small"
          aria-label={ask}
          data-testid="inventory-entity-ask"
          onClick={(event) => {
            event.stopPropagation();
            actions.onAsk(entity);
          }}
        >
          <QuestionAnswerOutlinedIcon fontSize="small" />
        </IconButton>
      </Tooltip>
      <Tooltip title={graph}>
        <IconButton
          size="small"
          aria-label={graph}
          data-testid="inventory-entity-open-graph"
          onClick={(event) => {
            event.stopPropagation();
            actions.onOpenInGraph(entity);
          }}
        >
          <AccountTreeOutlinedIcon fontSize="small" />
        </IconButton>
      </Tooltip>
    </Box>
  );
}
