/**
 * Settings › Usage — this project's current-period spend against its budget
 * (gap G13).
 *
 * READ-ONLY, and that is the surface's design rather than an unfinished half.
 * A project's ceiling is a platform decision: the write routes are gated on
 * `models.admin.project_budgets.edit`, which no project role carries. Console ›
 * Budgets is where a limit is set. This page tells the people spending the
 * money where they stand.
 *
 * ## Three things here are ABSENT rather than zero
 *
 *  - `spend_available: false` means no accumulator row exists for this period.
 *    That is a fact about the write-back pipeline, not about the project, so it
 *    renders as "no data" and never as $0.00 — the second would claim the
 *    project made no billed calls.
 *  - `percent_used` is null for an unlimited project. There is no denominator,
 *    so there is no bar, and a 0% bar would imply a ceiling that exists.
 *  - `can_see_amounts: false` means the server REMOVED the five cost fields for
 *    this member. Percentages, the threshold and the period survive, so the
 *    usage bar still renders; the money simply is not there to show, and this
 *    page says which case it is in rather than rendering blanks.
 */
import { memo } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { formatSmallUsd } from '@/shared/lib/money';

import { useProjectUsage, type ProjectUsage, type UsageScope } from './api/projectUsageApi';

const DASH = '—';

function money(value: number | null | undefined): string {
  if (value === null || value === undefined) return DASH;
  // Not `toFixed(2)`: a sub-cent spend is real spend, and `$0.00` would claim
  // none (#6682).
  return formatSmallUsd(value);
}

/** The bar's colour: past the project's own warning threshold, then past 100%. */
function barColor(percent: number, warningPct: number): 'primary' | 'warning' | 'error' {
  if (percent >= 100) return 'error';
  if (percent >= warningPct) return 'warning';
  return 'primary';
}

function UsageFigure({ label, value }: { readonly label: string; readonly value: string }) {
  return (
    <Box sx={styles.figure}>
      <Typography variant="labelMedium" color="text.secondary">
        {label}
      </Typography>
      <Typography variant="headingSmall" component="p">{value}</Typography>
    </Box>
  );
}

/** Says where the limit comes from when it is the platform default (issue 4903). */
function DefaultLimitNote({ source }: { readonly source: string | undefined }) {
  if (source !== 'governance_default') return null;
  return (
    <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="settings-usage-default-limit">
      {t(
        'settings.usage.platformDefaultLimit',
        'This limit is the platform default. It counts for the whole project, not for each person.',
      )}
    </Typography>
  );
}

/**
 * The Limit figure. A person who may not see amounts has no `effective_limit`
 * in the payload, and "Unlimited" would then be wrong for a scope that has a
 * limit: say that one is set and who sees its amount.
 */
function limitFigure(usage: ProjectUsage): string {
  const limited = usage.limit_source === 'explicit' || usage.limit_source === 'governance_default';
  if (usage.can_see_amounts === false && limited) {
    return t('settings.usage.limitHidden', 'A limit is set. Its amount is visible to project administrators.');
  }
  if (usage.effective_limit === null || usage.effective_limit === undefined) {
    return t('settings.usage.unlimited', 'Unlimited');
  }
  return money(usage.effective_limit);
}

function UsageBody({ usage, scope }: { readonly usage: ProjectUsage; readonly scope: UsageScope }) {
  const percentUsed = usage.percent_used;
  const warningPct = usage.warning_pct ?? 80;
  const unlimited = percentUsed === null || percentUsed === undefined;

  return (
    <>
      <Box sx={styles.figures}>
        <UsageFigure
          label={t('settings.usage.spend', 'Spent this period')}
          value={usage.spend_available === false ? DASH : money(usage.spend)}
        />
        <UsageFigure
          label={t('settings.usage.limit', 'Limit')}
          value={limitFigure(usage)}
        />
        <UsageFigure
          label={t('settings.usage.remaining', 'Remaining')}
          value={money(usage.remaining)}
        />
      </Box>

      <DefaultLimitNote source={usage.limit_source} />

      {unlimited ? (
        <Typography variant="bodyMedium" color="text.secondary">
          {scope === 'user'
            ? t('settings.usage.noMemberCeiling', 'You have no enforced spend ceiling in this project this period.')
            : t(
                'settings.usage.noCeiling',
                'This project has no enforced spend ceiling this period.',
              )}
        </Typography>
      ) : (
        <Box sx={styles.bar} data-testid="settings-usage-bar">
          <LinearProgress
            variant="determinate"
            value={Math.min(100, percentUsed)}
            color={barColor(percentUsed, warningPct)}
            sx={(theme) => ({ height: '0.5rem', borderRadius: theme.vars.shape.radiusSm })}
          />
          <Typography variant="bodySmall" color="text.secondary">
            {t('settings.usage.percent', '{{percent}}% of the limit used', {
              percent: percentUsed.toFixed(1),
            })}
          </Typography>
        </Box>
      )}

      {/* The server removed the money for this member. Saying so beats
          rendering five dashes that read as "nothing was spent". */}
      {usage.can_see_amounts === false ? (
        <Alert severity="info" data-testid="settings-usage-redacted">
          {t(
            'settings.usage.redacted',
            'Cost figures are visible to project administrators. Your usage percentage and period are shown above.',
          )}
        </Alert>
      ) : null}

      {usage.spend_available === false ? (
        <Alert severity="info" data-testid="settings-usage-no-data">
          {t(
            'settings.usage.noData',
            'No billed usage has been recorded for this period yet.',
          )}
        </Alert>
      ) : null}

      <Typography variant="bodySmall" color="text.secondary">
        {t('settings.usage.period', 'Period {{start}} to {{end}}', {
          start: usage.period_start ?? DASH,
          end: usage.period_end ?? DASH,
        })}
      </Typography>
    </>
  );
}

interface UsageProps {
  readonly projectId?: string | undefined;
  /** `user` shows the caller's own member budget (#6732). */
  readonly scope?: UsageScope | undefined;
}

const Usage = memo(({ projectId, scope = 'project' }: UsageProps) => {
  const query = useProjectUsage(projectId, scope);

  return (
    <Box sx={styles.container} data-testid="settings-usage" data-scope={scope}>
      {scope === 'user' ? (
        <Typography variant="bodyMedium" color="text.secondary" data-testid="settings-usage-member-scope">
          {t('settings.usage.memberScope', 'Your own usage against your budget in this project.')}
        </Typography>
      ) : null}
      {query.isLoading ? <LinearProgress data-testid="settings-usage-loading" /> : null}

      {/* Reported as the failure it is. An empty panel renders identically to
          "this project has spent nothing", which is a different claim (#130).
          The blocking panel is for when there is NOTHING to show. A refetch
          that fails over figures already on screen (a Refresh click, a window
          refocus, a remount past the stale time) keeps those figures and says
          they are stale; a Refresh click also raises its toast (#6672). */}
      {query.isError && query.data === undefined ? (
        <Alert severity="error" data-testid="settings-usage-error">
          {t('settings.usage.error', 'Failed to load usage for this project.')}
        </Alert>
      ) : null}
      {query.isError && query.data !== undefined ? (
        <Alert severity="warning" data-testid="settings-usage-stale">
          {t('settings.usage.stale', 'Showing the last loaded figures; they could not be updated.')}
        </Alert>
      ) : null}

      {query.data !== undefined ? <UsageBody usage={query.data} scope={scope} /> : null}
    </Box>
  );
});

Usage.displayName = 'Usage';

export default Usage;

const styles: Record<string, SxProps<Theme>> = {
  container: {
    display: 'flex',
    flexDirection: 'column',
    gap: '1rem',
    padding: '1.5rem',
    width: '100%',
  },
  figures: { display: 'flex', gap: '2.5rem', flexWrap: 'wrap' },
  figure: { display: 'flex', flexDirection: 'column', gap: '0.25rem' },
  bar: { display: 'flex', flexDirection: 'column', gap: '0.375rem', maxWidth: '32rem' },
};
