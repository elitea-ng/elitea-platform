/**
 * Admin › Configuration › LLM Proxy — the Usage report.
 *
 * ## The screen this restores
 *
 * LiteLLM's admin UI had a Usage page — spend over time, a per-model table,
 * per-key and per-team breakdowns, token and request counts — and ADR-0015
 * removed LiteLLM without replacing it. Migration 0084's own header records what
 * that cost: the budget accumulator holds money per (scope, scope_id, period)
 * and nothing else, so "the port of that page has a meter and nothing else".
 * `gateway.llm_usage_events` is the per-request ledger 0084 added, and this is
 * the platform-wide reading of it.
 *
 * The product already has a PROJECT-scoped usage view (Settings → Usage). What
 * had no home anywhere was the operator's question — what is this deployment
 * spending in total, on which providers and models, and who accounts for it —
 * which previously could only be answered by opening every project in turn.
 *
 * ## Every number here is a report, and none of them is a control
 *
 * No budget decision reads this ledger and nothing on this screen writes. The
 * counters that ENFORCE budgets are `gateway.llm_budget_accumulators`, authored
 * on `/admin/app/governance`; summing the two together would double-count, and
 * this panel never presents one as the other.
 *
 * ## Why each section carries its own failure
 *
 * A breakdown that failed to load renders exactly like a breakdown with nothing
 * in it, and "nothing was spent" is the reassuring reading. The server answers
 * with a per-section error for that reason and this panel shows each one where
 * its table would have been, rather than collapsing them into a single banner
 * that would leave three working tables looking broken.
 */
import type { ReactNode } from 'react';
import { useMemo, useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Paper from '@mui/material/Paper';
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableContainer from '@mui/material/TableContainer';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { UsageWindowSelect } from './LlmProxyModelsPanel';
import { UsageBreakdown, costLabel, countLabel } from './LlmProxyUsageBreakdown';
import {
  useAdminLlmUsage,
  type LlmUsageDay,
  type LlmUsageOffsets,
  type LlmUsageSection,
  type LlmUsageTotals,
} from './api/adminLlmUsageApi';
import type { UsageWindow } from './api/usageWindow';

/** One headline figure. */
function StatTile({ label, value, hint }: {
  readonly label: string;
  readonly value: string;
  readonly hint?: string;
}): ReactNode {
  return (
    <Paper
      variant="outlined"
      sx={{ padding: '0.75rem 1rem', minWidth: '10rem', flex: '1 1 10rem' }}
    >
      <Typography variant="bodySmall" color="text.secondary">
        {label}
      </Typography>
      <Typography variant="headingSmall" component="p">
        {value}
      </Typography>
      {hint !== undefined ? (
        <Typography variant="bodySmall" color="text.secondary">
          {hint}
        </Typography>
      ) : null}
    </Paper>
  );
}

function UsageTotalsRow({ totals }: { readonly totals: LlmUsageTotals }): ReactNode {
  return (
    <Box sx={{ display: 'flex', gap: '0.75rem', flexWrap: 'wrap' }} data-testid="llm-proxy-usage-totals">
      <StatTile
        label={t('pages.admin.llmProxy.usage.spend', 'Spend')}
        value={costLabel(totals.cost_usd)}
      />
      <StatTile
        label={t('pages.admin.llmProxy.usage.requests', 'Requests')}
        value={countLabel(totals.requests)}
      />
      <StatTile
        label={t('pages.admin.llmProxy.usage.tokens', 'Tokens')}
        value={countLabel(totals.total_tokens)}
        // The split is the hint rather than two more tiles: prompt and
        // completion tokens are almost always read as a ratio of the total, not
        // as figures in their own right.
        hint={t('pages.admin.llmProxy.usage.tokenSplit', 'in {{prompt}} / out {{completion}}', {
          prompt: countLabel(totals.prompt_tokens),
          completion: countLabel(totals.completion_tokens),
        })}
      />
      <StatTile
        label={t('pages.admin.llmProxy.usage.models', 'Models called')}
        value={countLabel(totals.models)}
      />
      <StatTile
        label={t('pages.admin.llmProxy.usage.projects', 'Projects')}
        value={countLabel(totals.projects)}
      />
    </Box>
  );
}

/**
 * The per-day series, as a table rather than a chart.
 *
 * A chart would need a plotting dependency this app does not carry, and the
 * question an operator brings to a daily series here — which day was expensive,
 * and how much — is answered exactly by the numbers. A shape that only conveys
 * a trend would be a downgrade for the auditing use this panel serves.
 */
function UsageSeries({ daily }: { readonly daily: readonly LlmUsageDay[] }): ReactNode {
  return (
    <TableContainer component={Paper} variant="outlined">
      <Table size="small" data-testid="llm-proxy-usage-daily">
        <TableHead>
          <TableRow>
            <TableCell>{t('pages.admin.llmProxy.usage.day', 'Day (UTC)')}</TableCell>
            <TableCell align="right">{t('pages.admin.llmProxy.usage.requests', 'Requests')}</TableCell>
            <TableCell align="right">{t('pages.admin.llmProxy.usage.tokens', 'Tokens')}</TableCell>
            <TableCell align="right">{t('pages.admin.llmProxy.usage.spend', 'Spend')}</TableCell>
          </TableRow>
        </TableHead>
        <TableBody>
          {daily.map((day) => (
            <TableRow key={day.day}>
              <TableCell>{day.day}</TableCell>
              <TableCell align="right">{countLabel(day.requests)}</TableCell>
              <TableCell align="right">{countLabel(day.total_tokens)}</TableCell>
              <TableCell align="right">{costLabel(day.cost_usd)}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </TableContainer>
  );
}

const FIRST_PAGES: LlmUsageOffsets = { models: 0, projects: 0, members: 0 };

export function LlmProxyUsagePanel(): ReactNode {
  // `usageWindow`, not `window`: the latter shadows the DOM global for the whole
  // of this function — the same naming rule `ModelsTab` states.
  const [usageWindow, setUsageWindow] = useState<UsageWindow>('24h');
  const [offsets, setOffsets] = useState<LlmUsageOffsets>(FIRST_PAGES);
  const { data, isPending, error } = useAdminLlmUsage(usageWindow, offsets);
  const { setModels, setProjects, setMembers } = useMemo(() => {
    const setter = (section: LlmUsageSection) => (offset: number) =>
      setOffsets((current) => ({ ...current, [section]: offset }));
    return { setModels: setter('models'), setProjects: setter('projects'), setMembers: setter('members') };
  }, []);

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: '1rem' }}>
      <Typography variant="bodySmall" color="text.secondary">
        {t(
          'pages.admin.llmProxy.usage.intro',
          'Every billed LLM request across the platform. This is a report over the usage ledger, not the counters that enforce budgets — budgets are authored under Model limits and rules.',
        )}
      </Typography>

      <UsageWindowSelect
        usageWindow={usageWindow}
        onChange={(next) => {
          setUsageWindow(next);
          setOffsets(FIRST_PAGES);
        }}
      />

      {/* The transport failure and the server's own refusal are separate
          statements. A 403 on the route and "the totals query timed out" call
          for different actions, and one alert saying "failed to load" would
          name neither. */}
      {error != null ? (
        <Alert severity="warning" data-testid="llm-proxy-usage-load-error">
          {t('pages.admin.llmProxy.usage.loadError', 'Failed to load the usage report.')}
        </Alert>
      ) : null}
      {data?.error !== undefined ? (
        <Alert severity="warning" data-testid="llm-proxy-usage-error">
          {data.error}
        </Alert>
      ) : null}

      {isPending ? (
        <LinearProgress aria-label={t('pages.admin.llmProxy.usage.loading', 'Loading usage')} />
      ) : null}

      {data !== undefined ? (
        <>
          <UsageTotalsRow totals={data.totals} />

          <Typography variant="headingSmall">
            {t('pages.admin.llmProxy.usage.byDay', 'By day')}
          </Typography>
          {data.daily_error !== undefined ? (
            <Alert severity="warning" data-testid="llm-proxy-usage-daily-error">
              {data.daily_error}
            </Alert>
          ) : null}
          {data.daily_error === undefined && data.daily.length === 0 ? (
            <Typography
              variant="bodySmall"
              color="text.secondary"
              data-testid="llm-proxy-usage-daily-empty"
            >
              {t('pages.admin.llmProxy.usage.noRows', 'No billed requests in this window.')}
            </Typography>
          ) : null}
          {data.daily.length > 0 ? <UsageSeries daily={data.daily} /> : null}

          <Box sx={{ display: 'flex', gap: '1.5rem', flexWrap: 'wrap', alignItems: 'flex-start' }}>
            <UsageBreakdown
              title={t('pages.admin.llmProxy.usage.byModel', 'By model')}
              detailHeading={t('pages.admin.llmProxy.usage.provider', 'Provider')}
              rows={data.models}
              total={data.models_total}
              offset={offsets.models}
              onOffset={setModels}
              error={data.models_error}
              testId="llm-proxy-usage-models"
            />
            <UsageBreakdown
              title={t('pages.admin.llmProxy.usage.byProject', 'By project')}
              detailHeading={t('pages.admin.llmProxy.usage.projectId', 'Project ID')}
              rows={data.projects}
              total={data.projects_total}
              offset={offsets.projects}
              onOffset={setProjects}
              error={data.projects_error}
              testId="llm-proxy-usage-projects"
            />
            <UsageBreakdown
              title={t('pages.admin.llmProxy.usage.byMember', 'By member')}
              detailHeading={t('pages.admin.llmProxy.usage.userId', 'User ID')}
              rows={data.members}
              total={data.members_total}
              offset={offsets.members}
              onOffset={setMembers}
              error={data.members_error}
              testId="llm-proxy-usage-members"
            />
          </Box>

          {/* Stated once, at the bottom. A member breakdown that silently
              omitted service accounts would be read as a complete accounting of
              the spend above it, and the two would not sum. */}
          <Typography variant="bodySmall" color="text.secondary">
            {t(
              'pages.admin.llmProxy.usage.memberNote',
              'Requests made without a resolvable member — service accounts and token-authenticated integrations — are counted in the totals and in the project breakdown, but not under any member.',
            )}
          </Typography>
        </>
      ) : null}
    </Box>
  );
}
