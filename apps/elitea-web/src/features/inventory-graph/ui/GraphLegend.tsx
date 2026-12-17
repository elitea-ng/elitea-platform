/**
 * The legend over the canvas (#3972): colour = layer, shape = type family,
 * each with the count `get_stats` reports. Collapsible, so it does not cover
 * the graph once read. The text says what the colour and shape say — colour
 * is never the only cue.
 */
import { useState } from 'react';

import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import Collapse from '@mui/material/Collapse';
import type { SxProps, Theme } from '@mui/material/styles';

import type { InventoryCount } from '@/entities/inventory';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { LAYER_GROUPS, OTHER_FAMILY, SHAPE_FAMILIES, shapeFamily, type ShapeFamily } from '../lib/graphEncoding';
import { useGraphTokens } from '../model/useGraphTokens';
import { ShapeGlyph } from './ShapeGlyph';

const wrapSx: SxProps<Theme> = (theme) => ({
  p: 0.5,
  borderRadius: theme.vars.shape.radiusSm,
  backgroundColor: theme.vars.palette.background.paper,
  border: `1px solid ${theme.vars.palette.divider}`,
});
const rowSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', gap: 0.5, mt: 0.5, mb: 0, p: 0, listStyle: 'none' };
const FAMILIES: readonly ShapeFamily[] = [...SHAPE_FAMILIES, OTHER_FAMILY];

export interface GraphLegendProps {
  readonly layers: readonly InventoryCount[];
  readonly types: readonly InventoryCount[];
}

function familyLabel(family: ShapeFamily['family']): string {
  switch (family) {
    case 'symbol':
      return t('inventory.legend.symbol', 'Code symbol');
    case 'file':
      return t('inventory.legend.file', 'File or module');
    case 'service':
      return t('inventory.legend.service', 'Service or API');
    case 'data':
      return t('inventory.legend.data', 'Data');
    case 'product':
      return t('inventory.legend.product', 'Product or domain');
    case 'knowledge':
      return t('inventory.legend.knowledge', 'Document');
    case 'other':
      return t('inventory.legend.other', 'Other');
  }
}

function countOf(counts: readonly InventoryCount[], names: readonly string[]): number {
  return counts.filter((entry) => names.includes(entry.name.toLowerCase())).reduce((sum, entry) => sum + entry.count, 0);
}

export function GraphLegend({ layers, types }: GraphLegendProps): React.JSX.Element {
  const [open, setOpen] = useState(true);
  // The same resolved tokens the canvas paints with, so a swatch and a node
  // are one colour in both schemes.
  const [element, setElement] = useState<HTMLDivElement | null>(null);
  const tokens = useGraphTokens(element);
  const layerColours = tokens?.layers ?? [];
  const mutedColour = tokens?.unknownLayer ?? 'currentColor';
  const familyCounts = new Map<string, number>();
  for (const entry of types) {
    const family = shapeFamily(entry.name).family;
    familyCounts.set(family, (familyCounts.get(family) ?? 0) + entry.count);
  }
  return (
    <Box ref={setElement} sx={wrapSx} data-testid="inventory-graph-legend">
      <BaseBtn
        variant="text"
        size="small"
        aria-expanded={open}
        data-testid="inventory-graph-legend-toggle"
        onClick={() => {
          setOpen((current) => !current);
        }}
      >
        {t('inventory.legend.title', 'Legend')}
      </BaseBtn>
      <Collapse in={open}>
        <Box component="ul" sx={rowSx} aria-label={t('inventory.legend.layers', 'Colour: layer')}>
          {LAYER_GROUPS.map((group) => (
            <Chip
              key={group.slot}
              component="li"
              size="small"
              variant="outlined"
              icon={<ShapeGlyph shape="ellipse" color={layerColours[group.slot] ?? mutedColour} />}
              label={t('inventory.legend.entry', '{{name}} ({{amount}})', {
                name: group.layers.join(' / '),
                amount: countOf(layers, group.layers).toLocaleString(),
              })}
            />
          ))}
          <Chip
            component="li"
            size="small"
            variant="outlined"
            icon={<ShapeGlyph shape="ellipse" color={mutedColour} />}
            label={t('inventory.legend.otherLayer', 'other layers')}
          />
        </Box>
        <Box component="ul" sx={rowSx} aria-label={t('inventory.legend.shapes', 'Shape: type')}>
          {FAMILIES.map((family) => (
            <Chip
              key={family.family}
              component="li"
              size="small"
              variant="outlined"
              icon={<ShapeGlyph shape={family.shape} color={mutedColour} />}
              label={t('inventory.legend.entry', '{{name}} ({{amount}})', {
                name: familyLabel(family.family),
                amount: (familyCounts.get(family.family) ?? 0).toLocaleString(),
              })}
            />
          ))}
        </Box>
      </Collapse>
    </Box>
  );
}
