/**
 * ui/ContextBudgetPanel.tsx — the presentational half of the context-budget
 * panel: given already-narrowed `ContextBudgetStats`, render the production
 * layout (`widgets/context-budget/ui/ContextBudgetExpanded.jsx` +
 * `ContextBudgetHeader.jsx` + `ContextBudgetProgress.jsx` +
 * `ContextBudgetStatsDisplay.jsx` in the old app, collapsed into one file
 * here — those four components existed to be shared with the compact and
 * collapsed variants, neither of which this rail renders).
 *
 * No data fetching lives here, so the whole display surface is renderable
 * from a plain object in a test.
 */
import type { ReactNode } from 'react';

import EditOutlinedIcon from '@mui/icons-material/EditOutlined';
import ExpandLessIcon from '@mui/icons-material/ExpandLess';
import ExpandMoreIcon from '@mui/icons-material/ExpandMore';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import type { Theme } from '@mui/material/styles';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { AttentionIcon } from '@/shared/ui/icons/attention-icon';
import { InfoIcon } from '@/shared/ui/icons/info-icon';

import { formatNumberWithSpaces, type ContextBudgetStats } from '../lib/contextStatus';

/** @public */
export interface ContextBudgetPanelProps {
  readonly stats: ContextBudgetStats;
  /**
   * Opens the context-settings editor. Omitted where the panel is read-only
   * (the collapsed rail has no room for the control).
   */
  readonly onEdit?: () => void;
  /**
   * #3939: the breakdown (the help text, the phase notice and the stat rows)
   * shows only while this is true; the header, the token line and the bar
   * always show. Defaults to true, the full card.
   */
  readonly expanded?: boolean;
  /** Shows the header's show/hide-details control; absent, the card cannot be folded. */
  readonly onToggleExpanded?: () => void;
}

/**
 * The window THIS conversation runs with (issue 2123): the one its latest reply was measured with, else the
 * conversation's own strategy. Never the reader's default, which applies to new conversations only.
 */
function windowValue(stats: ContextBudgetStats): string {
  if (stats.runtime?.legacy) return t('widgets.contextBudget.legacy', 'Existing run');
  const mode = stats.runtime?.budgetMode ?? stats.budgetMode;
  return mode === 'full' ? t('contextBudget.mode.full', 'Full') : t('contextBudget.mode.balanced', 'Balanced');
}

/** Unknown runtime usage shows the selected policy without inventing counts. */
function visibleStatRows(stats: ContextBudgetStats): readonly { readonly key: string; readonly label: string; readonly value: string }[] {
  const messages = {
    key: 'messages',
    label: t('widgets.contextBudget.messages', 'Messages'),
    value: String(stats.messageGroups),
  };
  const mode = { key: 'mode', label: t('widgets.contextBudget.mode', 'Window'), value: windowValue(stats) };
  if (!stats.usageAvailable) return [mode];
  if (stats.runtime) return [
    mode,
    { key: 'window', label: t('widgets.contextBudget.window', 'Total window'), value: formatNumberWithSpaces(stats.runtime.totalTokens) },
    ...(stats.runtime.providerUsage ? [
      { key: 'provider-input', label: t('widgets.contextBudget.providerInput', 'Input used'), value: formatNumberWithSpaces(stats.runtime.providerUsage.inputTokens) },
      { key: 'provider-output', label: t('widgets.contextBudget.providerOutput', 'Output used'), value: formatNumberWithSpaces(stats.runtime.providerUsage.outputTokens) },
    ] : []),
    { key: 'output', label: stats.runtime.autoOutput ? t('widgets.contextBudget.autoOutput', 'Minimum output allowance (Auto)') : t('widgets.contextBudget.output', 'Reserved for output'), value: formatNumberWithSpaces(stats.runtime.reservedOutputTokens) },
    { key: 'margin', label: t('widgets.contextBudget.margin', 'Safety margin'), value: formatNumberWithSpaces(stats.runtime.safetyMarginTokens) },
    ...(stats.maxTokens < stats.runtime.totalTokens - stats.runtime.reservedOutputTokens - stats.runtime.safetyMarginTokens
      ? [{ key: 'input-limit', label: t('widgets.contextBudget.inputLimit', 'Provider input limit'), value: formatNumberWithSpaces(stats.maxTokens) }]
      : []),
  ];
  return [
    mode,
    messages,
    { key: 'summaries', label: t('widgets.contextBudget.summaries', 'Summaries'), value: String(stats.summariesGenerated) },
    { key: 'strategy', label: t('widgets.contextBudget.strategy', 'Strategy'), value: stats.strategyName },
  ];
}

export function ContextBudgetPanel({ stats, onEdit, expanded = true, onToggleExpanded }: ContextBudgetPanelProps): ReactNode {
  // The bar itself caps at 100%; the number above it does not (the old app
  // shows the true over-budget percentage and flags it with the warning icon).
  const barPercentage = Math.min(stats.utilizationPercentage ?? 0, 100);

  return (
    <Box
      data-testid="context-budget-panel"
      sx={(theme: Theme) => ({
        display: 'flex',
        flexDirection: 'column',
        width: '100%',
        paddingY: theme.spacing(1),
        background: theme.vars.palette.background.secondary,
        border: `0.0625rem solid ${theme.vars.palette.border.lines}`,
        borderRadius: theme.vars.shape.radiusMd,
      })}
    >
      <Box sx={(theme: Theme) => ({ display: 'flex', alignItems: 'center', gap: theme.spacing(0.5), paddingX: theme.spacing(2) })}>
        <Typography
          variant="labelSmall"
          sx={(theme: Theme) => ({ color: theme.vars.palette.text.secondary })}
        >
          {t('widgets.contextBudget.title', 'Context Budget')}
        </Typography>
        <Tooltip
          title={t('widgets.contextBudget.info', 'Shows how much of your conversation context window is being used')}
          placement="top"
        >
          <Box sx={{ display: 'flex' }} data-testid="context-budget-info-icon">
            <InfoIcon width={16} height={16} />
          </Box>
        </Tooltip>
        <Box sx={headerActionsSx}>
          {onEdit !== undefined && (
            <Tooltip
              title={t('widgets.contextBudget.editDefaultTooltip', 'Edit the default for new conversations')}
              placement="top"
            >
              <IconButton
                size="small"
                sx={headerButtonSx}
                aria-label={t('widgets.contextBudget.editDefaultTooltip', 'Edit the default for new conversations')}
                data-testid="context-budget-edit-button"
                onClick={onEdit}
              >
                <EditOutlinedIcon fontSize="inherit" />
              </IconButton>
            </Tooltip>
          )}
          {onToggleExpanded !== undefined && <DetailsToggle expanded={expanded} onToggle={onToggleExpanded} />}
        </Box>
      </Box>

      <Box sx={(theme: Theme) => ({ display: 'flex', flexDirection: 'column', gap: theme.spacing(0.5), paddingX: theme.spacing(2), paddingY: theme.spacing(1) })}>
        <Box sx={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
          <Typography
            variant="bodySmall"
            data-testid="context-budget-tokens"
            sx={(theme: Theme) => ({ color: theme.vars.palette.text.secondary })}
          >
            {stats.usageAvailable ? t('widgets.contextBudget.tokens', '{{tokens}} tokens', { tokens: stats.tokensDisplay }) : t('widgets.contextBudget.unknown', 'Usage not yet measured')}
          </Typography>
          <Box sx={(theme: Theme) => ({ display: 'flex', alignItems: 'center', gap: theme.spacing(0.5) })}>
            <Typography
              variant="bodySmall"
              data-testid="context-budget-utilization"
              sx={(theme: Theme) => ({ color: theme.vars.palette.text.secondary })}
            >
              {stats.usageAvailable ? t('widgets.contextBudget.percentage', '{{percentage}}%', { percentage: stats.utilizationPercentage }) : '—'}
            </Typography>
            {stats.isHighUtilization && (
              <Tooltip
                title={t('widgets.contextBudget.highUsage', 'Context usage is high. Consider configuring budget settings.')}
                placement="top-start"
              >
                <Box sx={{ display: 'flex' }} data-testid="context-budget-attention-icon">
                  <AttentionIcon width={16} height={16} />
                </Box>
              </Tooltip>
            )}
          </Box>
        </Box>
        {stats.usageAvailable && <ProgressBar percentage={barPercentage} isHigh={stats.isHighUtilization} />}
      </Box>

      {/* A compaction in progress or interrupted is state, not breakdown: it shows folded too. */}
      {!expanded && <ContextPhaseNotice stats={stats} />}
      {expanded && <ContextBudgetDetails stats={stats} />}
    </Box>
  );
}

/** The breakdown under the bar: shown in the full card, folded away in the compact one (#3939). */
function ContextBudgetDetails({ stats }: ContextBudgetPanelProps): ReactNode {
  return (
    <Box data-testid="context-budget-details" sx={{ display: 'flex', flexDirection: 'column' }}>
      {stats.runtime && <Typography variant="bodySmall" sx={{ paddingX: 2, paddingBottom: 1 }}>
        {stats.runtime.providerUsage
          ? t('widgets.contextBudget.providerHelp', 'Provider-reported input and output for the latest model call, including cached input and reasoning. The safety margin is excluded from the available window. The next request is estimated separately for automatic compaction.')
          : stats.runtime.autoOutput
          ? t('widgets.contextBudget.autoEstimateHelp', 'Estimated input for the latest model call. Auto lets output use remaining window space, up to the model maximum. A minimum output allowance and safety margin are reserved. When enabled, automatic compaction starts at 90% of usable input.')
          : t('widgets.contextBudget.estimateHelp', 'Estimated input for the latest model call, within the usable input budget. Output and the safety margin are reserved separately. When enabled, automatic compaction starts at 90%.')}
      </Typography>}
      <ContextPhaseNotice stats={stats} />
      {visibleStatRows(stats).map((row) => (
        <Box
          key={row.key}
          data-testid={`context-budget-stat-${row.key}`}
          sx={(theme: Theme) => ({ display: 'flex', alignItems: 'center', paddingX: theme.spacing(2) })}
        >
          <Typography
            variant="bodySmall"
            sx={(theme: Theme) => ({ flex: 1, color: theme.vars.palette.text.default })}
          >
            {t('widgets.contextBudget.statLabel', '{{label}}:', { label: row.label })}
          </Typography>
          <Typography
            variant="bodySmall"
            sx={(theme: Theme) => ({ color: theme.vars.palette.text.secondary, textTransform: 'capitalize' })}
          >
            {row.value}
          </Typography>
        </Box>
      ))}
    </Box>
  );
}

/**
 * The collapsed rail's form of the same reading: the utilisation percentage
 * over a short coloured status line, with the full breakdown in a tooltip.
 *
 * Ported from `apps/elitea-ui/src/[fsd]/widgets/context-budget/ui/
 * ContextBudgetCollapsed.jsx` (its `container` / `percentageWrapper` /
 * `lineContainer` / `lineIndicator` styles verbatim). Measured on the live
 * production rail: the collapsed foot shows `0` `%` above a 2.25rem line, and
 * nothing else.
 *
 * This branch did not exist here. The full `ContextBudgetPanel` was rendered
 * into the collapsed 44px-wide rail, so its title, token line, progress bar
 * and three stat rows each wrapped to one word per line and the card's right
 * edge sat ~18px past the right edge of the viewport.
 */
export function ContextBudgetCollapsed({ stats }: ContextBudgetPanelProps): ReactNode {
  return (
    <Tooltip
      title={stats.usageAvailable ? t('widgets.contextBudget.collapsedTooltip', '{{tokens}} tokens — {{percentage}}% of the context budget', {
        tokens: stats.tokensDisplay,
        percentage: stats.utilizationPercentage,
      }) : t('widgets.contextBudget.unknown', 'Usage not yet measured')}
      placement="left"
    >
      <Box
        data-testid="context-budget-collapsed"
        sx={{ width: '100%', display: 'flex', flexDirection: 'column', alignItems: 'center', gap: '0.2rem', cursor: 'default' }}
      >
        <Typography
          variant="bodySmall"
          data-testid="context-budget-utilization"
          sx={(theme: Theme) => ({ color: theme.vars.palette.text.default })}
        >
          {stats.usageAvailable ? t('widgets.contextBudget.collapsedPercentage', '{{percentage}}%', { percentage: stats.utilizationPercentage }) : '—'}
        </Typography>
        {stats.usageAvailable && <Box sx={{ width: '2.25rem', height: '0.1875rem' }}>
          <Box
            data-testid="context-budget-progress"
            data-percentage={Math.min(stats.utilizationPercentage ?? 0, 100)}
            sx={(theme: Theme) => ({
              width: '100%',
              height: '100%',
              borderRadius: theme.vars.shape.radiusPill,
              backgroundColor: stats.isHighUtilization ? theme.vars.palette.warning.yellow : theme.vars.palette.success.main,
            })}
          />
        </Box>}
      </Box>
    </Tooltip>
  );
}

function ProgressBar({ percentage, isHigh }: { readonly percentage: number; readonly isHigh: boolean }): ReactNode {
  return (
    <Box aria-hidden sx={{ height: '0.375rem', alignSelf: 'stretch', position: 'relative' }}>
      <Box
        sx={(theme: Theme) => ({
          position: 'absolute',
          inset: 0,
          backgroundColor: theme.vars.palette.border.lines,
          borderRadius: theme.vars.shape.radiusPill,
        })}
      />
      {/*
        * Decorative: the same number is already on screen as text
        * ("9%"), so a second `progressbar` role would only make a screen
        * reader read the figure twice. `data-percentage` is the width in a
        * form a test can read — the width itself lands in a generated class,
        * not in an inline style.
        */}
      <Box
        data-testid="context-budget-progress"
        data-percentage={percentage}
        sx={(theme: Theme) => ({
          position: 'absolute',
          left: 0,
          top: 0,
          bottom: 0,
          width: `${percentage}%`,
          backgroundColor: isHigh ? theme.vars.palette.warning.yellow : theme.vars.palette.success.main,
          borderRadius: theme.vars.shape.radiusPill,
        })}
      />
    </Box>
  );
}

/** The pencil sits at the end of the header row, where the reference puts it (`ContextBudgetHeader.jsx`), then the details toggle. */
const headerActionsSx = { marginLeft: 'auto', display: 'flex', alignItems: 'center', gap: 0.5 };
const headerButtonSx = { padding: 0 };

/** #3939: folds the breakdown away so the card takes one header and one bar of the rail, as the reference's footer widget did. */
function DetailsToggle({ expanded, onToggle }: { readonly expanded: boolean; readonly onToggle: () => void }): ReactNode {
  const label = expanded
    ? t('widgets.contextBudget.hideDetails', 'Hide context details')
    : t('widgets.contextBudget.showDetails', 'Show context details');
  return (
    <Tooltip title={label} placement="top">
      <IconButton
        size="small"
        sx={headerButtonSx}
        aria-label={label}
        aria-expanded={expanded}
        data-testid="context-budget-toggle"
        onClick={onToggle}
      >
        {expanded ? <ExpandLessIcon fontSize="inherit" /> : <ExpandMoreIcon fontSize="inherit" />}
      </IconButton>
    </Tooltip>
  );
}

function ContextPhaseNotice({ stats }: ContextBudgetPanelProps): ReactNode {
  const runtime = stats.runtime;
  if (!runtime || runtime.phase === 'measured') return null;
  const text = runtime.phase === 'compacted'
    ? t('widgets.contextBudget.compacted', 'Context compacted. The conversation history remains available.')
    : runtime.active ? t('widgets.contextBudget.compacting', 'Compacting context…')
      : t('widgets.contextBudget.compactionInterrupted', 'Compaction stopped before completion.');
  return <Typography component="output" variant="bodySmall" sx={{ paddingX: 2, paddingBottom: 1 }}>{text}</Typography>;
}
