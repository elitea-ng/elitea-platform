/**
 * The effective scope of a source, on its row (issue 3889): what the next
 * ingestion reads. A source with no patterns reads every supported file of its
 * branch, and the row says so, because that is the run that costs the most.
 */
import Typography from '@mui/material/Typography';

import type { InventorySource } from '@/entities/inventory';
import { t } from '@/shared/i18n';

import { refreshDecision, refreshIsStale } from '../lib/refreshReason';
import { patternLines } from '../lib/sourceScope';

const scopeSx = { color: 'role.textMuted', overflowWrap: 'anywhere' } as const;
const refusedSx = { color: 'role.warning', overflowWrap: 'anywhere' } as const;

/** A commit as the short form a person reads; the whole SHA is the tooltip. */
function shortCommit(sha: string): string {
  return sha.slice(0, 7);
}

/** A stored time as the reader's local date and time, or the text itself when it is not a date. */
function localTime(stored: string): string {
  const parsed = new Date(stored.includes('Z') || /[+-]\d\d:?\d\d$/.test(stored) ? stored : `${stored}Z`);
  return Number.isNaN(parsed.getTime()) ? stored : parsed.toLocaleString();
}

function listed(stored: string): string {
  return patternLines(stored).split('\n').join(', ');
}

/** The refresh job's last decision and the time it was written, for a source that follows its branch. */
function RefreshLines({ source }: { readonly source: InventorySource }): React.JSX.Element {
  const decision = refreshDecision(source.refreshReason);
  // A decision nobody has renewed for a while is not shown as the present: the
  // job may be paused. A refusal stays shown, with the time it was last seen.
  const stale = refreshIsStale(source.refreshCheckedAt, Date.now());
  return (
    <>
      {decision === null || (stale && decision.tone === 'ok') ? null : (
        <Typography
          variant="bodySmall"
          sx={decision.tone === 'refused' ? refusedSx : scopeSx}
          data-testid="inventory-source-refresh-reason"
        >
          {decision.text}
        </Typography>
      )}
      <Typography variant="bodySmall" sx={stale ? refusedSx : scopeSx} data-testid="inventory-source-refresh-checked">
        {checkedText(source.refreshCheckedAt, stale)}
      </Typography>
    </>
  );
}

function checkedText(checkedAt: string, stale: boolean): string {
  if (checkedAt === '') return t('inventory.refresh.neverChecked', 'The refresh job has not checked this source yet.');
  const time = localTime(checkedAt);
  return stale
    ? t('inventory.refresh.stale', 'Last checked {{time}}. It has not checked since; automatic refresh may be paused.', { time })
    : t('inventory.refresh.checkedAt', 'Last checked {{time}}.', { time });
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
    <>
      <Typography variant="bodySmall" sx={scopeSx} data-testid="inventory-source-scope">
        {include}
        {exclude}
      </Typography>
      <Typography variant="bodySmall" sx={scopeSx} data-testid="inventory-source-indexed">
        {source.commitSha === '' ? (
          t('inventory.sources.indexedNever', 'Not indexed yet')
        ) : (
          <span title={source.commitSha}>
            {t('inventory.sources.indexedAt', 'Indexed at {{commit}} on {{time}}', {
              commit: shortCommit(source.commitSha),
              time: localTime(source.indexedAt),
            })}
          </span>
        )}
        {' · '}
        {source.autoRefresh
          ? t('inventory.sources.refreshOn', 'Auto-refresh: on')
          : t('inventory.sources.refreshOff', 'Auto-refresh: off')}
      </Typography>
      {source.autoRefresh ? <RefreshLines source={source} /> : null}
    </>
  );
}
