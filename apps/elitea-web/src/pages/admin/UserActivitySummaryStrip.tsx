/**
 * The User activity drawer's "Activity summary" strip (ADR-0058 E10.4b,
 * issue 2707).
 *
 * The audit rows below it are administrative and security actions, so for an
 * ordinary user who chats every day they are usually empty. This strip shows
 * what that person did use, per UTC day of the drawer's window: the model
 * calls they made in any project and the runs that called a model. Both come
 * from the gateway request log (`getUserActivitySummary`); a run that made no
 * model call is not counted, and the label says so rather than "runs".
 *
 * Every count links to Analytics › Users for this person in the main app,
 * which opens on their detail over that one UTC day
 * (`/settings/analytics?user_id=&date_from=&date_to=`). Analytics is
 * project-scoped: it shows the project selected in the main app, so a day's
 * calls made in other projects are not all there; the caption says so.
 */
import Box from '@mui/material/Box';
import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';
import type { ReactNode } from 'react';

import { t } from '@/shared/i18n';

import { useUserActivitySummary, type UserActivitySummaryResult } from './api/adminAuditApi';

/**
 * The main app's Analytics page. The main app is served under `/app/`
 * (VITE_BASE_URI in every deployment), as AdminAccessDenied's home link is.
 */
const ANALYTICS_URL = '/app/settings/analytics';

/** Analytics › Users for `userId` over the UTC day `date` (YYYY-MM-DD). */
function analyticsUserHref(userId: number, date: string): string {
  const query = new URLSearchParams({
    user_id: String(userId),
    date_from: `${date}T00:00:00.000Z`,
    date_to: `${date}T23:59:59.999Z`,
  });
  return `${ANALYTICS_URL}?${query.toString()}`;
}

export interface UserActivitySummaryStripProps {
  readonly userId: number;
  /** The drawer's applied window: the strip covers the same days as the rows below it. */
  readonly dateFrom: Date;
  readonly dateTo: Date;
}

export function UserActivitySummaryStrip({ userId, dateFrom, dateTo }: UserActivitySummaryStripProps): ReactNode {
  const summary = useUserActivitySummary(userId, dateFrom, dateTo);
  return (
    <Box
      component="section"
      aria-label={t('pages.admin.users.activity.summary.heading', 'Activity summary')}
      data-testid="user-activity-summary"
      sx={(theme) => ({
        display: 'flex',
        flexDirection: 'column',
        gap: 1,
        padding: 1.5,
        border: `1px solid ${theme.vars.palette.role.border}`,
        borderRadius: theme.vars.shape.radiusMd,
      })}
    >
      <Typography variant="labelMedium" component="h3">
        {t('pages.admin.users.activity.summary.heading', 'Activity summary')}
      </Typography>
      <Typography variant="bodySmall" color="role.textMuted">
        {t(
          'pages.admin.users.activity.summary.scope',
          'Model calls and runs that called a model, per UTC day, in any project. Each count opens Analytics for the project selected in the main app.',
        )}
      </Typography>
      <SummaryBody summary={summary} userId={userId} />
    </Box>
  );
}

function SummaryBody({ summary, userId }: { readonly summary: UserActivitySummaryResult; readonly userId: number }): ReactNode {
  if (summary.tooWide) {
    return (
      <Typography variant="bodySmall">
        {t('pages.admin.users.activity.summary.tooWide', 'The summary covers at most 90 days. Choose a shorter range.')}
      </Typography>
    );
  }
  if (summary.accountGone) {
    return (
      <Typography variant="bodySmall" role="alert">
        {t('pages.admin.users.activity.summary.accountGone', 'This account no longer exists. Reload the Users page.')}
      </Typography>
    );
  }
  if (summary.unavailable) {
    return (
      <Typography variant="bodySmall" color="role.textMuted">
        {t(
          'pages.admin.users.activity.summary.unavailable',
          'The activity summary is not available on this deployment: it has no gateway request log.',
        )}
      </Typography>
    );
  }
  if (summary.isError) {
    return (
      <Typography variant="bodySmall" role="alert">
        {t('pages.admin.users.activity.summary.loadError', 'Failed to load the activity summary.')}
      </Typography>
    );
  }
  if (summary.days.length === 0) {
    return (
      <Typography variant="bodySmall" color="role.textMuted">
        {summary.isFetching
          ? t('pages.admin.users.activity.summary.loading', 'Loading…')
          : t('pages.admin.users.activity.summary.empty', 'No model calls in this range.')}
      </Typography>
    );
  }
  return (
    <Box component="ul" sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, margin: 0, padding: 0, listStyle: 'none' }}>
      {summary.days.map((day) => (
        <Box
          component="li"
          key={day.date}
          data-testid="user-activity-summary-day"
          sx={(theme) => ({
            display: 'flex',
            flexDirection: 'column',
            gap: 0.5,
            paddingInline: 1,
            paddingBlock: 0.5,
            backgroundColor: theme.vars.palette.role.surface,
            borderRadius: theme.vars.shape.radiusSm,
          })}
        >
          <Typography variant="labelSmall" color="role.textMuted">
            {day.date}
          </Typography>
          <Link
            href={analyticsUserHref(userId, day.date)}
            target="_blank"
            rel="noopener noreferrer"
            variant="bodySmall"
            aria-label={t('pages.admin.users.activity.summary.dayLabel', '{{date}}: {{calls}} model calls, {{runs}} runs that called a model', {
              date: day.date,
              calls: day.model_calls,
              runs: day.runs_with_model_calls,
            })}
          >
            <Box component="span" sx={{ display: 'block' }}>
              {t('pages.admin.users.activity.summary.modelCalls', 'Model calls: {{count}}', { count: day.model_calls })}
            </Box>
            <Box component="span" sx={{ display: 'block' }}>
              {t('pages.admin.users.activity.summary.runs', 'Runs that called a model: {{count}}', {
                count: day.runs_with_model_calls,
              })}
            </Box>
          </Link>
        </Box>
      ))}
    </Box>
  );
}
