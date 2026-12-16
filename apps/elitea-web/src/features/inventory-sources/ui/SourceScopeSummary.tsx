/**
 * The effective scope of a source, on its row (issue 3889): what the next
 * ingestion reads. A source with no patterns reads every supported file of its
 * branch, and the row says so, because that is the run that costs the most.
 */
import Typography from '@mui/material/Typography';

import type { InventorySource } from '@/entities/inventory';
import { t } from '@/shared/i18n';

import { patternLines } from '../lib/sourceScope';

const scopeSx = { color: 'role.textMuted', overflowWrap: 'anywhere' } as const;

function listed(stored: string): string {
  return patternLines(stored).split('\n').join(', ');
}

export function SourceScopeSummary({ source }: { readonly source: InventorySource }): React.JSX.Element {
  const include =
    source.filePatterns === ''
      ? t('inventory.sources.scopeAll', 'Scope: every supported file')
      : t('inventory.sources.scopeInclude', 'Scope: {{patterns}}', { patterns: listed(source.filePatterns) });
  const exclude =
    source.excludePatterns === ''
      ? ''
      : t('inventory.sources.scopeExclude', ' · excludes {{patterns}}', {
          patterns: listed(source.excludePatterns),
        });
  return (
    <Typography variant="bodySmall" sx={scopeSx} data-testid="inventory-source-scope">
      {include}
      {exclude}
    </Typography>
  );
}
