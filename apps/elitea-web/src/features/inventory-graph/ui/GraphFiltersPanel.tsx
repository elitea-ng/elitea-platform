/**
 * The inspector's Filters tab (#3972): how far a walk goes (depth), how much
 * the canvas holds (limit), and which layers, types, relations and source a
 * walk keeps. Depth and limit are part of the URL (the caller writes them);
 * the rest narrow the next read.
 */
import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import FormGroup from '@mui/material/FormGroup';
import FormLabel from '@mui/material/FormLabel';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import type { SxProps, Theme } from '@mui/material/styles';

import type { InventoryCount } from '@/entities/inventory';
import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';

import { GRAPH_LIMITS } from '../lib/exploredGraph';
import type { GraphScope } from '../model/useGraphExplorer';

const panelSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2 };
const groupSx: SxProps<Theme> = { maxHeight: (theme) => theme.spacing(25), overflowY: 'auto', flexWrap: 'nowrap' };

export interface GraphFiltersPanelProps {
  readonly depth: number;
  readonly limit: number;
  readonly onBounds: (bounds: { readonly depth: number; readonly limit: number }) => void;
  readonly scope: GraphScope;
  readonly onScope: (scope: GraphScope) => void;
  readonly layers: readonly InventoryCount[];
  readonly types: readonly InventoryCount[];
  /** The relation types on the canvas now. */
  readonly relations: readonly string[];
  readonly sources: readonly string[];
}

function toggled(list: readonly string[], value: string): readonly string[] {
  return list.includes(value) ? list.filter((entry) => entry !== value) : [...list, value];
}

function Checklist({
  label,
  testId,
  options,
  checked,
  onToggle,
}: {
  readonly label: string;
  readonly testId: string;
  readonly options: readonly { readonly name: string; readonly count: number | null }[];
  readonly checked: readonly string[];
  readonly onToggle: (name: string) => void;
}): React.JSX.Element {
  return (
    <Box component="fieldset" data-testid={testId} sx={{ border: 0, p: 0, m: 0 }}>
      <FormLabel component="legend">{label}</FormLabel>
      <FormGroup sx={groupSx}>
        {options.map((option) => (
          <FormControlLabel
            key={option.name}
            control={
              <BaseCheckbox
                size="small"
                checked={checked.includes(option.name)}
                onChange={() => {
                  onToggle(option.name);
                }}
              />
            }
            label={
              option.count === null
                ? option.name
                : t('inventory.graph.facetCount', '{{name}} ({{amount}})', {
                    name: option.name,
                    amount: option.count.toLocaleString(),
                  })
            }
          />
        ))}
      </FormGroup>
    </Box>
  );
}

export function GraphFiltersPanel(props: GraphFiltersPanelProps): React.JSX.Element {
  const { depth, limit, onBounds, scope, onScope, layers, types, relations, sources } = props;
  return (
    <Box sx={panelSx} data-testid="inventory-graph-filters-panel">
      <TextField
        select
        size="small"
        label={t('inventory.filters.depth', 'Depth (hops)')}
        value={depth}
        slotProps={{ htmlInput: { 'data-testid': 'inventory-graph-depth' } }}
        onChange={(event) => {
          onBounds({ depth: Number(event.target.value), limit });
        }}
      >
        {[1, 2, 3].map((value) => (
          <MenuItem key={value} value={value}>
            {value}
          </MenuItem>
        ))}
      </TextField>
      <TextField
        select
        size="small"
        label={t('inventory.filters.limit', 'Node limit')}
        value={limit}
        slotProps={{ htmlInput: { 'data-testid': 'inventory-graph-limit' } }}
        onChange={(event) => {
          onBounds({ depth, limit: Number(event.target.value) });
        }}
      >
        {GRAPH_LIMITS.map((value) => (
          <MenuItem key={value} value={value}>
            {value.toLocaleString()}
          </MenuItem>
        ))}
      </TextField>
      <Checklist
        label={t('inventory.graph.layer', 'Layer')}
        testId="inventory-graph-filter-layers"
        options={layers}
        checked={scope.layers}
        onToggle={(name) => {
          onScope({ ...scope, layers: toggled(scope.layers, name) });
        }}
      />
      <Checklist
        label={t('inventory.graph.type', 'Type')}
        testId="inventory-graph-filter-types"
        options={types}
        checked={scope.types}
        onToggle={(name) => {
          onScope({ ...scope, types: toggled(scope.types, name) });
        }}
      />
      <Checklist
        label={t('inventory.filters.relations', 'Relations')}
        testId="inventory-graph-filter-relations"
        options={relations.map((name) => ({ name, count: null }))}
        checked={scope.relations}
        onToggle={(name) => {
          onScope({ ...scope, relations: toggled(scope.relations, name) });
        }}
      />
      <TextField
        select
        size="small"
        label={t('inventory.graph.source', 'Source')}
        value={scope.source}
        slotProps={{ htmlInput: { 'data-testid': 'inventory-graph-source' } }}
        onChange={(event) => {
          onScope({ ...scope, source: event.target.value });
        }}
      >
        <MenuItem value="">{t('inventory.graph.anySource', 'Any source')}</MenuItem>
        {sources.map((name) => (
          <MenuItem key={name} value={name}>
            {name}
          </MenuItem>
        ))}
      </TextField>
    </Box>
  );
}
