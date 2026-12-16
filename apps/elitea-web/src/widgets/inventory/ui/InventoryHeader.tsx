/**
 * The band above the Inventory workspace's tabs (issue 3922): WHICH inventory
 * this is, and what it holds. With two inventories in a project, a workspace
 * with no name could be either; a new one read as a blank page.
 */
import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { HeaderSummary } from '../lib/headerSummary';

const headerSx: SxProps<Theme> = {
  flexShrink: 0,
  display: 'flex',
  flexDirection: 'column',
  gap: 0.5,
  padding: '1rem 1.5rem 0.5rem',
};
const mutedSx: SxProps<Theme> = (theme: Theme) => ({ color: theme.vars.palette.role.textMuted });

export interface InventoryHeaderProps {
  readonly name: string;
  readonly description: string;
  readonly summary: HeaderSummary;
}

function summaryLine(summary: HeaderSummary): string {
  const counts = t(
    'inventory.header.summary',
    'Sources: {{sources}} · Entities: {{entities}} · Relations: {{relations}}',
    {
      sources: summary.sources.toLocaleString(),
      entities: (summary.entities ?? 0).toLocaleString(),
      relations: (summary.relations ?? 0).toLocaleString(),
    },
  );
  const lastRun =
    summary.lastCompletedRun === ''
      ? t('inventory.header.neverRun', 'No completed run yet')
      : t('inventory.header.lastRun', 'Last completed run: {{when}}', {
          when: new Date(summary.lastCompletedRun).toLocaleString(),
        });
  return `${counts} · ${lastRun}`;
}

export function InventoryHeader({ name, description, summary }: InventoryHeaderProps): React.JSX.Element {
  // Until the status read answers there is nothing honest to count: "0
  // entities" about a graph nobody read yet would be the empty-state hint's
  // false twin.
  const known = summary.entities !== null;
  return (
    <Box sx={headerSx} data-testid="inventory-header">
      <Typography variant="headingSmall" component="h1" data-testid="inventory-header-name">
        {name}
      </Typography>
      {description === '' ? null : (
        <Typography variant="bodyMedium" sx={mutedSx} data-testid="inventory-header-description">
          {description}
        </Typography>
      )}
      {known ? (
        <Typography variant="bodySmall" sx={mutedSx} data-testid="inventory-header-summary">
          {summaryLine(summary)}
        </Typography>
      ) : null}
      {known && summary.entities === 0 ? (
        <Typography variant="bodySmall" data-testid="inventory-header-empty">
          {t('inventory.header.empty', 'Add a source, then run ingestion to build this inventory’s graph.')}
        </Typography>
      ) : null}
    </Box>
  );
}
