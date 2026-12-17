/**
 * The three facets that narrow the entity list: type, layer and source.
 *
 * THE SEARCH BOX IS THE WORKSPACE'S, not this row's (#3972). One query seeds
 * the graph canvas and narrows this list, so it lives in the header both
 * tabs share; a second box here would hold a second, different query.
 *
 * Each option shows the count `get_stats` reports for it (#3971), so a user
 * sees how large a narrowing is before choosing it.
 */
import Box from '@mui/material/Box';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import type { SxProps, Theme } from '@mui/material/styles';

import type { InventoryCount } from '@/entities/inventory';
import { t } from '@/shared/i18n';

import type { GraphFilter } from '../model/useGraphBrowser';

const rowSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 1, mb: 1 };
const facetSx: SxProps<Theme> = (theme) => ({ minWidth: theme.spacing(20) });

export interface GraphFiltersProps {
  readonly filter: GraphFilter;
  readonly types: readonly InventoryCount[];
  readonly layers: readonly InventoryCount[];
  readonly sources: readonly string[];
  readonly onChange: (filter: GraphFilter) => void;
}

export function GraphFilters({ filter, types, layers, sources, onChange }: GraphFiltersProps): React.JSX.Element {
  return (
    <Box sx={rowSx} data-testid="inventory-graph-filters">
      <Facet
        testId="inventory-filter-type"
        label={t('inventory.graph.type', 'Type')}
        anyLabel={t('inventory.graph.anyType', 'Any type')}
        value={filter.entityType}
        options={types}
        onChange={(value) => {
          onChange({ ...filter, entityType: value });
        }}
      />
      <Facet
        testId="inventory-filter-layer"
        label={t('inventory.graph.layer', 'Layer')}
        anyLabel={t('inventory.graph.anyLayer', 'Any layer')}
        value={filter.layer}
        options={layers}
        onChange={(value) => {
          onChange({ ...filter, layer: value });
        }}
      />
      <Facet
        testId="inventory-filter-source"
        label={t('inventory.graph.source', 'Source')}
        anyLabel={t('inventory.graph.anySource', 'Any source')}
        value={filter.sourceToolkit}
        options={sources.map((name) => ({ name, count: null }))}
        onChange={(value) => {
          onChange({ ...filter, sourceToolkit: value });
        }}
      />
    </Box>
  );
}

interface FacetOption {
  readonly name: string;
  readonly count: number | null;
}

interface FacetProps {
  readonly testId: string;
  readonly label: string;
  readonly anyLabel: string;
  readonly value: string;
  readonly options: readonly FacetOption[];
  readonly onChange: (value: string) => void;
}

/**
 * One facet.
 *
 * It renders even with no options, and that is deliberate: an empty select
 * says "this graph holds no layers", while a control that disappears says
 * nothing at all and leaves the user wondering where the filter went.
 *
 * The option's ACCESSIBLE NAME is the value alone; the count is beside it in
 * the visible label. A count inside the name would make "class" a different
 * option every time the graph grew.
 */
function Facet({ testId, label, anyLabel, value, options, onChange }: FacetProps): React.JSX.Element {
  return (
    <TextField
      select
      size="small"
      sx={facetSx}
      label={label}
      value={value}
      slotProps={{ htmlInput: { 'data-testid': testId } }}
      onChange={(event) => {
        onChange(event.target.value);
      }}
    >
      <MenuItem value="">{anyLabel}</MenuItem>
      {options.map((option) => (
        <MenuItem key={option.name} value={option.name} aria-label={option.name}>
          {option.count === null
            ? option.name
            : t('inventory.graph.facetCount', '{{name}} ({{amount}})', {
                name: option.name,
                amount: option.count.toLocaleString(),
              })}
        </MenuItem>
      ))}
    </TextField>
  );
}
