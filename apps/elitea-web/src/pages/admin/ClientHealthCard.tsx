/**
 * The Client health card of the Security signals overview (ADR-0058 §12,
 * E9.12, issue 2704): what the clients reported, from
 * `GET /console/security_signals/client_health`.
 *
 * - One row per client kind (web, desktop, mobile) with its reports, the
 *   people who sent them and its policy. A kind with no report says why:
 *   reporting is forbidden, off by default, or simply quiet
 *   (`./clientHealthModel`).
 * - A sparkline of the last 24 hours, the top error classes with their
 *   route template and the support reference of their newest report, and
 *   the app versions that reported most.
 * - Aggregates only: the route answers no user id, email or message text.
 * - The card asks nothing of a caller the console document does not open
 *   the Security signals item for, and nothing while the document is
 *   unknown; such a caller sees no card. Should the server still refuse
 *   the read (403: the caller's roles changed since the document was
 *   read), the card is not shown either: a refusal is an answer about
 *   access, not a failed read.
 * - A failed read says so with a retry, never as "no reports".
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { isRefusal } from './accessRead';
import { useClientHealth, type ClientHealth } from './api/adminSecuritySignalsApi';
import { ClientHealthSparkline } from './ClientHealthSparkline';
import {
  VERSION_ROWS,
  hourPoints,
  kindLabel,
  lastDayTotal,
  policyLabel,
  quietReason,
  quietReasonText,
} from './clientHealthModel';
import { SecurityPanel } from './SecurityPanel';

type KindRow = ClientHealth['kinds'][number];
type ErrorRow = ClientHealth['top_errors'][number];

const listSx = { listStyle: 'none', m: 0, p: 0, display: 'flex', flexDirection: 'column', gap: 0.5 } as const;
const numberSx = { color: 'role.text', fontVariantNumeric: 'tabular-nums' } as const;

const DATE_TIME = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' });

function KindEntry({ kind }: { readonly kind: KindRow }): ReactNode {
  const reason = quietReason(kind.policy);
  return (
    <Box
      component="li"
      sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, minWidth: '10rem' }}
      data-testid={`client-health-kind-${kind.kind}`}
      data-count={kind.reports}
      data-policy={kind.policy}
    >
      <Typography variant="bodySmall" component="span" sx={{ color: 'role.textMuted' }}>
        {kindLabel(kind.kind)} · {policyLabel(kind.policy)}
      </Typography>
      <Typography variant="headingMedium" component="span">
        {kind.reports}
      </Typography>
      {kind.reports === 0 ? (
        <Typography variant="bodySmall" sx={{ color: 'role.text' }} data-testid={`client-health-quiet-${kind.kind}`} data-reason={reason}>
          {quietReasonText(reason)}
        </Typography>
      ) : (
        <Typography variant="bodySmall" sx={{ color: 'role.text' }}>
          {t('pages.admin.securitySignals.clientHealth.people', 'People who reported: {{count}}', { count: kind.reporting_users })}
        </Typography>
      )}
    </Box>
  );
}

function ErrorEntry({ error }: { readonly error: ErrorRow }): ReactNode {
  const detail = [kindLabel(error.kind), error.route_template, error.latest_support_reference].filter(Boolean).join(' · ');
  return (
    <Box component="li" sx={{ display: 'flex', justifyContent: 'space-between', gap: 2 }} data-testid="client-health-error">
      <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0 }}>
        <Typography variant="bodyMedium" component="span" sx={{ overflowWrap: 'anywhere' }}>
          {error.error_class}
        </Typography>
        <Typography variant="bodySmall" component="span" sx={{ color: 'role.textMuted', overflowWrap: 'anywhere' }}>
          {detail}
        </Typography>
      </Box>
      <Typography variant="bodySmall" component="span" sx={numberSx}>
        {error.reports}
      </Typography>
    </Box>
  );
}

function Section({ title, testId, children }: { readonly title: string; readonly testId: string; readonly children: ReactNode }): ReactNode {
  return (
    <Box component="section" sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }} data-testid={testId}>
      <Typography variant="headingSmall" component="h3">
        {title}
      </Typography>
      {children}
    </Box>
  );
}

function windowText(health: ClientHealth): string {
  if (health.oldest_at === null || health.newest_at === null) {
    return t('pages.admin.securitySignals.clientHealth.window.empty', 'The window holds no report.');
  }
  return t(
    'pages.admin.securitySignals.clientHealth.window.span',
    'Reports in the window: {{reports}}. People who reported: {{users}}. Oldest {{oldest}}, newest {{newest}}.',
    {
      reports: health.reports,
      users: health.reporting_users,
      oldest: DATE_TIME.format(new Date(health.oldest_at)),
      newest: DATE_TIME.format(new Date(health.newest_at)),
    },
  );
}

function HealthBody({ health }: { readonly health: ClientHealth }): ReactNode {
  const points = hourPoints(health);
  return (
    <>
      <Box component="ul" sx={{ listStyle: 'none', m: 0, p: 0, display: 'flex', flexWrap: 'wrap', gap: 3 }} data-testid="client-health-kinds">
        {health.kinds.map((kind) => (
          <KindEntry key={kind.kind} kind={kind} />
        ))}
      </Box>
      <Typography variant="bodySmall" sx={{ color: 'role.text' }} data-testid="client-health-window">
        {windowText(health)}
      </Typography>
      <Section
        title={t('pages.admin.securitySignals.clientHealth.lastDay', 'Reports in the last 24 hours: {{count}}', { count: lastDayTotal(health) })}
        testId="client-health-last-day"
      >
        <ClientHealthSparkline points={points} />
      </Section>
      {health.top_errors.length > 0 ? (
        <Section title={t('pages.admin.securitySignals.clientHealth.topErrors', 'Top errors')} testId="client-health-top-errors">
          <Box component="ol" sx={listSx}>
            {health.top_errors.map((error) => (
              <ErrorEntry key={`${error.kind}:${error.error_class}:${error.route_template ?? ''}`} error={error} />
            ))}
          </Box>
        </Section>
      ) : null}
      {health.versions.length > 0 ? (
        <Section title={t('pages.admin.securitySignals.clientHealth.versions', 'Versions')} testId="client-health-versions">
          <Box component="ol" sx={listSx}>
            {health.versions.slice(0, VERSION_ROWS).map((row) => (
              <Box component="li" key={`${row.kind}:${row.platform}:${row.app_version}`} sx={{ display: 'flex', justifyContent: 'space-between', gap: 2 }}>
                <Typography variant="bodySmall" component="span" sx={{ color: 'role.text' }}>
                  {kindLabel(row.kind)} · {row.platform} · {row.app_version}
                </Typography>
                <Typography variant="bodySmall" component="span" sx={numberSx}>
                  {row.reports}
                </Typography>
              </Box>
            ))}
          </Box>
        </Section>
      ) : null}
    </>
  );
}

export function ClientHealthCard(): ReactNode {
  const { allowed, query } = useClientHealth();
  if (allowed !== true || isRefusal(query.error)) return null;
  return (
    <SecurityPanel title={t('pages.admin.securitySignals.clientHealth.title', 'Client health')} testId="client-health-card">
      {query.isPending ? <LinearProgress /> : null}
      {query.isError ? (
        <Alert
          severity="error"
          data-testid="client-health-error-state"
          action={
            <Button color="inherit" size="small" onClick={() => void query.refetch()}>
              {t('pages.admin.securitySignals.retry', 'Retry')}
            </Button>
          }
        >
          {t('pages.admin.securitySignals.clientHealth.error', 'The client reports could not be read.')}
        </Alert>
      ) : null}
      {query.data === undefined ? null : <HealthBody health={query.data} />}
    </SecurityPanel>
  );
}
