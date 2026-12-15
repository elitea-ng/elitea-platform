/**
 * The Dry run control of the rule editor (ADR-0058 E5.15, issue 2417): the
 * editor's draft is replayed over the stored signals of the last 7, 14 or
 * 30 days through the evaluator's own counting, and the answer is how many
 * times the rule would have fired and the first ten fires. Nothing is saved
 * and nothing is raised.
 *
 * The answer says when the scan's bound cut it short, and when coalesced
 * signals (which have no row of their own) make the count a lower bound. A
 * match names a person only by the subject surrogate the ledger stores.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';

import { adminWritableWhen } from './adminWriteAccess';
import { useAdminConsole } from './api/adminConsoleApi';
import {
  useDryRunSecuritySignalRule,
  type RuleDraft,
  type SecuritySignalRule,
  type SecuritySignalRuleDryRun,
} from './api/securitySignalRulesApi';
import { rulesWritable } from './securityRulesModel';
import { signalTime } from './securitySignalLabels';

const RANGES = [7, 14, 30] as const;

function Notes({ result }: { readonly result: SecuritySignalRuleDryRun }): ReactNode {
  return (
    <>
      {result.truncated ? (
        <Alert severity="warning" data-testid="security-rule-dry-run-truncated" data-by={result.truncated_by ?? ''}>
          {result.truncated_by === 'time'
            ? t('pages.admin.securityRules.dryRun.truncatedTime', 'The read hit its time limit after {{count}} signals: the result covers only those.', { count: result.scanned })
            : t('pages.admin.securityRules.dryRun.truncatedRows', 'The read stopped at {{count}} signals: the result covers only those. Try a shorter range.', { count: result.max_rows })}
        </Alert>
      ) : null}
      {result.lower_bound ? (
        <Alert severity="info" data-testid="security-rule-dry-run-lower-bound">
          {t('pages.admin.securityRules.dryRun.lowerBound', '{{count}} repeated signals were folded into summaries and are not stored one by one, so the rule would have fired at least this often.', { count: result.coalesced })}
        </Alert>
      ) : null}
    </>
  );
}

function Matches({ result }: { readonly result: SecuritySignalRuleDryRun }): ReactNode {
  if (result.matches.length === 0) return null;
  return (
    <Box component="ol" sx={{ m: 0, pl: 3, display: 'flex', flexDirection: 'column', gap: 1 }} data-testid="security-rule-dry-run-matches">
      {result.matches.map((match) => (
        <li key={`${match.group_key}:${match.window_start}`} data-testid="security-rule-dry-run-match">
          <Typography variant="bodySmall" component="div">
            {signalTime(match.fired_at)} · {match.subject ?? match.target ?? match.group_key}
          </Typography>
          <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted', overflowWrap: 'anywhere' }}>
            {t('pages.admin.securityRules.dryRun.members', '{{count}} members; signals: {{ids}}', {
              count: match.members,
              ids: match.contributing_signal_ids.join(', '),
            })}
          </Typography>
        </li>
      ))}
    </Box>
  );
}

function Result({ result }: { readonly result: SecuritySignalRuleDryRun }): ReactNode {
  const count = result.lower_bound
    ? t('pages.admin.securityRules.dryRun.countAtLeast', 'Would have fired at least {{count}} times over {{scanned}} stored signals.', { count: result.fires, scanned: result.scanned })
    : t('pages.admin.securityRules.dryRun.count', 'Would have fired {{count}} times over {{scanned}} stored signals.', { count: result.fires, scanned: result.scanned });
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }} data-testid="security-rule-dry-run-result" data-fires={result.fires}>
      <Typography variant="bodyMedium" data-testid="security-rule-dry-run-count">{count}</Typography>
      <Notes result={result} />
      <Matches result={result} />
    </Box>
  );
}

export interface SecurityRuleDryRunProps {
  readonly rule: SecuritySignalRule;
  /** The editor's draft; undefined while the form has a value the server would refuse. */
  readonly draft: RuleDraft | undefined;
}

export function SecurityRuleDryRun({ rule, draft }: SecurityRuleDryRunProps): ReactNode {
  const run = adminWritableWhen('security-signals', rulesWritable(useAdminConsole())).guard(useDryRunSecuritySignalRule());
  const [days, setDays] = useState<number>(7);
  // The values the shown result was computed for: a change of the form or
  // the range hides it, so an old count never sits beside new values.
  const current = JSON.stringify({ draft, days });
  const [ranFor, setRanFor] = useState<string | null>(null);
  const fresh = ranFor === current;
  return (
    <Box component="section" sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }} data-testid="security-rule-dry-run"
      aria-label={t('pages.admin.securityRules.dryRun.title', 'Dry run')}>
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {t('pages.admin.securityRules.dryRun.intro', 'See what the values above would have caught in the stored signals. Nothing is saved.')}
      </Typography>
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1.5, flexWrap: 'wrap' }}>
        <TextField select size="small" sx={{ minWidth: '10rem' }} value={days}
          label={t('pages.admin.securityRules.dryRun.range', 'Over the last')}
          onChange={(event) => setDays(Number(event.target.value))}
          slotProps={{ htmlInput: { 'data-testid': 'security-rule-dry-run-range' } }}>
          {RANGES.map((entry) => (
            <MenuItem key={entry} value={entry}>{t('pages.admin.securityRules.dryRun.days', '{{count}} days', { count: entry })}</MenuItem>
          ))}
        </TextField>
        <Button size="small" variant="secondary" disabled={draft === undefined || run.isPending} data-testid="security-rule-dry-run-start"
          onClick={() => { if (draft !== undefined) { setRanFor(current); run.mutate({ rule, draft, days }); } }}>
          {t('pages.admin.securityRules.dryRun.start', 'Dry run')}
        </Button>
      </Box>
      {fresh && run.isError ? (
        <Alert severity="error" data-testid="security-rule-dry-run-error">
          {serverErrorMessage(run.error, t('pages.admin.securityRules.dryRun.error', 'The dry run could not be done.'))}
        </Alert>
      ) : null}
      {!fresh || run.data === undefined ? null : <Result result={run.data} />}
    </Box>
  );
}
