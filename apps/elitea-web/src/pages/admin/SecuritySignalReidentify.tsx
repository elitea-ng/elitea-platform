/**
 * Resolve: re-identification of a pseudonym in a signal's drawer (ADR-0058
 * decision 7 and decision 8, E7.3, issue 2431).
 *
 * A person in a signal (its actor, the person it is about, or the author of
 * the content) is a pseudonym. A holder of `security.signals.reidentify`
 * (the console action `security_signals_reidentify`; no built-in role holds
 * it) resolves one with a stated reason, and the answer is shown here, in
 * the drawer, and nowhere else: it is component state, never the query
 * cache, a URL, a toast or a log line, and it is gone when the drawer moves
 * to another signal. Without the action, nothing here renders.
 *
 * The console only: the project view never resolves. Presentation only: the
 * server is the gate, and its refusal (403 for a reason that does not allow
 * the person, 503 when the attempt could not be recorded) is shown as a
 * message.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { ShortIds } from '@/shared/ui/IdText';

import { adminWritableWhen } from './adminWriteAccess';
import { useAdminConsole } from './api/adminConsoleApi';
import type { SecuritySignalDetail } from './api/securitySignalListApi';
import {
  useReidentify,
  type ReidentifyRole,
  type SecuritySignalReidentification,
} from './api/securitySignalTriageApi';
import { SecuritySignalReidentifyDialog, type ReidentifyChoice } from './SecuritySignalReidentifyDialog';
import { isPersonType, SIGNAL_ACTION } from './securitySignalAccess';

/** The roles of the signal that hold a person, in reading order. */
function personRoles(detail: SecuritySignalDetail): ReidentifyRole[] {
  const roles: ReidentifyRole[] = [];
  if (isPersonType(detail.actor.type)) roles.push('actor');
  if (isPersonType(detail.target?.type)) roles.push('affected');
  if ((detail.signal.provenance?.author ?? '') !== '') roles.push('author');
  return roles;
}

const ITEM = 'security-signals';

function roleLabel(role: ReidentifyRole): string {
  switch (role) {
    case 'actor':
      return t('pages.admin.securitySignals.reidentify.role.actor', 'the actor');
    case 'affected':
      return t('pages.admin.securitySignals.reidentify.role.affected', 'the person the signal is about');
    case 'author':
    default:
      return t('pages.admin.securitySignals.reidentify.role.author', 'the author');
  }
}

function Answer({ answer }: { readonly answer: SecuritySignalReidentification }): ReactNode {
  const person = answer.person;
  if (answer.outcome !== 'resolved' || person === null) {
    return (
      <Alert severity="info" data-testid="security-signal-reidentify-answer" data-role={answer.role} data-outcome="erased">
        {t('pages.admin.securitySignals.reidentify.erased', 'This person was erased. Nobody can be named.')}
      </Alert>
    );
  }
  const unknown = t('pages.admin.securitySignals.reidentify.noAccount', 'no account (kept for a legal hold)');
  return (
    <Alert severity="warning" data-testid="security-signal-reidentify-answer" data-role={answer.role} data-outcome="resolved">
      <Typography variant="bodySmall">
        <ShortIds text={t('pages.admin.securitySignals.reidentify.person', '{{role}}: user {{id}}, {{name}}, {{email}}', {
          role: roleLabel(answer.role), id: person.user_id, name: person.display_name ?? unknown, email: person.email ?? unknown,
        })} />
      </Typography>
    </Alert>
  );
}

type Answers = Partial<Record<ReidentifyRole, SecuritySignalReidentification>>;

function Resolver({ detail, roles }: { readonly detail: SecuritySignalDetail; readonly roles: readonly ReidentifyRole[] }): ReactNode {
  // No console item carries the permission; the caller holds the action
  // (SecuritySignalReidentify renders this only then).
  const resolve = adminWritableWhen(ITEM, true).guard(useReidentify(detail.signal_id));
  const [role, setRole] = useState<ReidentifyRole | null>(null);
  // One answer per role: resolving the author keeps the actor's answer.
  const [answers, setAnswers] = useState<Answers>({});
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }} data-testid="security-signal-reidentify">
      <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1 }}>
        {roles.map((entry) => (
          <Button key={entry} size="small" variant="secondary" data-testid={`security-signal-reidentify-${entry}`}
            onClick={() => { resolve.reset(); setRole(entry); }}
          >
            {t('pages.admin.securitySignals.reidentify.action', 'Resolve {{role}}', { role: roleLabel(entry) })}
          </Button>
        ))}
      </Box>
      {roles.map((entry) => {
        const answer = answers[entry];
        return answer === undefined ? null : <Answer key={entry} answer={answer} />;
      })}
      <SecuritySignalReidentifyDialog
        open={role !== null}
        subject={role === null ? '' : roleLabel(role)}
        busy={resolve.isPending}
        error={resolve.isError ? serverErrorMessage(resolve.error, t('pages.admin.securitySignals.reidentify.error', 'The person could not be resolved.')) : undefined}
        onClose={() => setRole(null)}
        onConfirm={(choice: ReidentifyChoice) => {
          if (role === null) return;
          resolve.mutate({ role, ...choice }, { onSuccess: (data) => { setAnswers((current) => ({ ...current, [role]: data })); setRole(null); } });
        }}
      />
    </Box>
  );
}

export function SecuritySignalReidentify({ detail }: { readonly detail: SecuritySignalDetail }): ReactNode {
  const holds = useAdminConsole().holdsAction(SIGNAL_ACTION.reidentify) === true;
  const roles = personRoles(detail);
  if (!holds || roles.length === 0) return null;
  // Keyed by the signal: an answer never outlives the signal it was for.
  return <Resolver key={detail.signal_id} detail={detail} roles={roles} />;
}
