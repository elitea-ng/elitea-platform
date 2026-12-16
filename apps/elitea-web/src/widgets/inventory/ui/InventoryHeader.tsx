/**
 * The band above the Inventory workspace's tabs (issue 3922): WHICH inventory
 * this is, and what it holds. With two inventories in a project, a workspace
 * with no name could be either; a new one read as a blank page.
 */
import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { PageHeader } from '@/shared/ui/page-frame';

import type { HeaderSummary } from '../lib/headerSummary';

const headerSx: SxProps<Theme> = {
  flexShrink: 0,
  display: 'flex',
  flexDirection: 'column',
  gap: 0.5,
  paddingTop: 2,
  paddingX: 3,
  paddingBottom: 1,
};
const mutedSx: SxProps<Theme> = (theme: Theme) => ({ color: theme.vars.palette.role.textMuted });

export interface InventoryHeaderProps {
  readonly name: string;
  readonly description: string;
  readonly summary: HeaderSummary;
  /** The status read failed: say so, rather than a band that could be an empty inventory. */
  readonly statusFailed: boolean;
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

/**
 * What to do first, for a graph with no entities. Nothing while a run is under
 * way (the Sources tab shows it) or before the read answered; "add a source"
 * only to an inventory that has none, since one that has a source needs a run.
 */
function emptyHint(summary: HeaderSummary): string | null {
  if (summary.entities !== 0 || summary.running) return null;
  if (summary.sources === 0) {
    return t('inventory.header.empty', 'Add a source, then run ingestion to build this inventory’s graph.');
  }
  return t('inventory.header.runFirst', 'Run ingestion to build this inventory’s graph.');
}

function SummaryLines({ summary, statusFailed }: Pick<InventoryHeaderProps, 'summary' | 'statusFailed'>) {
  if (statusFailed) {
    return (
      <Typography variant="bodySmall" sx={mutedSx} data-testid="inventory-header-status-failed">
        {t('inventory.header.statusFailed', 'The status of this inventory could not be read.')}
      </Typography>
    );
  }
  // Until the status read answers there is nothing honest to count: "0
  // entities" about a graph nobody read yet would be the empty-state hint's
  // false twin.
  if (summary.entities === null) return null;
  const hint = emptyHint(summary);
  return (
    <>
      <Typography variant="bodySmall" sx={mutedSx} data-testid="inventory-header-summary">
        {summaryLine(summary)}
      </Typography>
      {hint === null ? null : (
        <Typography variant="bodySmall" data-testid="inventory-header-empty">
          {hint}
        </Typography>
      )}
    </>
  );
}

export function InventoryHeader({ name, description, summary, statusFailed }: InventoryHeaderProps): React.JSX.Element {
  return (
    <Box sx={headerSx} data-testid="inventory-header">
      <PageHeader
        title={<span data-testid="inventory-header-name">{name}</span>}
        subtitle={description === '' ? null : <span data-testid="inventory-header-description">{description}</span>}
      />
      <SummaryLines summary={summary} statusFailed={statusFailed} />
    </Box>
  );
}
