/**
 * The triage of one security signal in its drawer (ADR-0058 decision 9,
 * E5.5b, issue 2670): the current state, a form that sets a state with a
 * reason code and an optional note, and the three response actions
 * (Suspend agent, Open user, Mark as false positive). Each action confirms
 * with a reason, then calls the route of E5.5a; the drawer and the list
 * read again after it.
 *
 * The note says at the field that it holds no personal data, counts to 500
 * characters and refuses to send beyond. It goes in the request body only:
 * never in a URL, a toast or a log line.
 *
 * Controls are presentation (`./securitySignalAccess`): the server refuses
 * what the caller may not do, and its refusal (a 403 on suspend_agent, a
 * 409 for an agent already suspended) is shown as a message, never retried.
 * The project view (`projectId` set) has no triage: the routes are central.
 *
 * Throttle user (E5.14c, issue 2677) is `./SecuritySignalThrottle`: it
 * takes a duration and a ceiling as well as a reason.
 *
 * Open user records the action (open_user) and links to the Users page. It
 * does not name the person: Resolve under Actor does (E7.3, issue 2431,
 * `./SecuritySignalReidentify`), and the name never goes into the link.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Link from '@mui/material/Link';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { SECURITY_SIGNALS_CONSOLE } from '@/shared/config/securitySignalsConsole';
import { t } from '@/shared/i18n';
import { exceedsLimit } from '@/shared/lib/textLimits';
import { CharacterCounter } from '@/shared/ui/CharacterCounter';

import type { SecuritySignalDetail } from './api/securitySignalListApi';
import {
  NOTE_MAX,
  REVIEW_REASONS,
  REVIEW_STATES,
  useReviewSignal,
  useSignalAction,
  type DrawerAction,
  type ReviewReason,
  type ReviewState,
} from './api/securitySignalTriageApi';
import { adminWritableWhen } from './adminWriteAccess';
import { SecuritySignalReasonDialog } from './SecuritySignalReasonDialog';
import { SecuritySignalThrottle } from './SecuritySignalThrottle';
import {
  isPersonType,
  openUserGate,
  reviewGate,
  signalAgentId,
  suspendGate,
  useSignalActions,
  type ActionGate,
} from './securitySignalAccess';
import { reviewReasonLabel } from './securitySignalTriageCopy';
import { triageLabel } from './securitySignalLabels';

const ITEM = 'security-signals';
const USERS_PATH = `${SECURITY_SIGNALS_CONSOLE.base}/users`;

interface FormProps {
  readonly signalId: string;
  /** The signal's current state; the form starts at it when a review can set it. */
  readonly current: string;
  readonly gate: ActionGate;
}

/** The state the form starts at: the signal's own when a review may set it. */
function initialState(current: string): ReviewState {
  return (REVIEW_STATES as readonly string[]).includes(current) ? (current as ReviewState) : 'acknowledged';
}

function ReviewForm({ signalId, current, gate }: FormProps): ReactNode {
  const review = adminWritableWhen(ITEM, !gate.disabled).guard(useReviewSignal(signalId));
  const [state, setState] = useState<ReviewState>(() => initialState(current));
  const [reason, setReason] = useState<ReviewReason | ''>('');
  const [note, setNote] = useState('');
  const over = exceedsLimit(note, NOTE_MAX);
  const blocked = gate.disabled || reason === '' || over || review.isPending;
  return (
    <Box component="form" sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }} data-testid="security-signal-review-form"
      onSubmit={(event) => {
        event.preventDefault();
        if (blocked) return;
        // A saved review clears the reason and the note: they are never
        // sent twice, nor carried to another state.
        review.mutate({ state, reasonCode: reason, note }, { onSuccess: () => { setReason(''); setNote(''); } });
      }}
    >
      <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1.5 }}>
        <TextField select size="small" sx={{ minWidth: '12rem' }} disabled={gate.disabled}
          label={t('pages.admin.securitySignals.respond.state', 'Set the state')} value={state}
          onChange={(event) => setState(event.target.value as ReviewState)}
          slotProps={{ htmlInput: { 'data-testid': 'security-signal-review-state' } }}
        >
          {REVIEW_STATES.map((entry) => (
            <MenuItem key={entry} value={entry}>{triageLabel(entry)}</MenuItem>
          ))}
        </TextField>
        <TextField select required size="small" sx={{ minWidth: '12rem' }} disabled={gate.disabled}
          label={t('pages.admin.securitySignals.reason.label', 'Reason')} value={reason}
          onChange={(event) => setReason(event.target.value as ReviewReason)}
          slotProps={{ htmlInput: { 'data-testid': 'security-signal-review-reason' } }}
        >
          {REVIEW_REASONS.map((entry) => (
            <MenuItem key={entry} value={entry}>{reviewReasonLabel(entry)}</MenuItem>
          ))}
        </TextField>
      </Box>
      <TextField multiline minRows={2} size="small" disabled={gate.disabled} value={note} error={over}
        label={t('pages.admin.securitySignals.respond.note', 'Note (optional)')}
        onChange={(event) => setNote(event.target.value)}
        helperText={t('pages.admin.securitySignals.respond.noteRule', 'Do not enter names, e-mail addresses or other personal data.')}
        slotProps={{ htmlInput: { 'data-testid': 'security-signal-review-note' } }}
      />
      <CharacterCounter value={note} maxLength={NOTE_MAX} data-testid="security-signal-review-note-counter" />
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1.5 }}>
        <Button type="submit" size="small" variant="contained" disabled={blocked} data-testid="security-signal-review-save">
          {t('pages.admin.securitySignals.respond.save', 'Save the state')}
        </Button>
        {gate.reason === undefined ? null : (
          <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="security-signal-review-disabled">
            {gate.reason}
          </Typography>
        )}
      </Box>
      {review.isError ? (
        <Alert severity="error" data-testid="security-signal-review-error">
          {serverErrorMessage(review.error, t('pages.admin.securitySignals.respond.saveError', 'The state could not be saved.'))}
        </Alert>
      ) : null}
    </Box>
  );
}

interface ActionSpec {
  readonly action: DrawerAction;
  readonly gate: ActionGate;
  readonly label: string;
  readonly title: string;
  readonly body: string;
  readonly alarm: boolean;
}

function actionSpecs(detail: SecuritySignalDetail, holds: ReturnType<typeof useSignalActions>): readonly ActionSpec[] {
  const namesPerson = isPersonType(detail.actor.type) || isPersonType(detail.target?.type);
  return [
    {
      action: 'suspend_agent', gate: suspendGate(holds, signalAgentId(detail)), alarm: true,
      label: t('pages.admin.securitySignals.respond.suspend', 'Suspend agent'),
      title: t('pages.admin.securitySignals.respond.suspendTitle', 'Suspend the agent?'),
      body: t('pages.admin.securitySignals.respond.suspendBody', 'The kill switch suspends the agent the signal names, and the suspension names this signal. It is resumed on the Kill switch page.'),
    },
    {
      action: 'open_user', gate: openUserGate(holds, namesPerson), alarm: false,
      label: t('pages.admin.securitySignals.respond.openUser', 'Open user'),
      title: t('pages.admin.securitySignals.respond.openUserTitle', 'Open the person’s record?'),
      body: t('pages.admin.securitySignals.respond.openUserRecorded', 'Opening is recorded on the signal, and the Users page opens. Resolve the person first under Actor to know whom to look for.'),
    },
    {
      action: 'false_positive', gate: reviewGate(holds), alarm: false,
      label: t('pages.admin.securitySignals.respond.falsePositive', 'Mark as false positive'),
      title: t('pages.admin.securitySignals.respond.falsePositiveTitle', 'Mark the signal as a false positive?'),
      body: t('pages.admin.securitySignals.respond.falsePositiveBody', 'The signal leaves the overview counts and shows as a false positive in the list.'),
    },
  ];
}

function Actions({ detail }: { readonly detail: SecuritySignalDetail }): ReactNode {
  const holds = useSignalActions();
  const specs = actionSpecs(detail, holds);
  const [open, setOpen] = useState<ActionSpec | null>(null);
  const act = adminWritableWhen(ITEM, !reviewGate(holds).disabled).guard(useSignalAction(detail.signal_id));
  const [opened, setOpened] = useState(false);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
      <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1 }}>
        {specs.map((spec) => (
          <Button key={spec.action} size="small" variant="secondary" disabled={spec.gate.disabled}
            title={spec.gate.reason} data-testid={`security-signal-action-${spec.action}`}
            data-disabled-reason={spec.gate.reason}
            onClick={() => { act.reset(); setOpen(spec); }}
          >
            {spec.label}
          </Button>
        ))}
      </Box>
      {specs.map((spec) => spec.gate.reason === undefined ? null : (
        <Typography key={spec.action} variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid={`security-signal-action-${spec.action}-reason`}>
          {spec.label}: {spec.gate.reason}
        </Typography>
      ))}
      {opened ? (
        <Alert severity="info" data-testid="security-signal-open-user-done">
          {t('pages.admin.securitySignals.respond.openUserDone', 'Recorded. Find the person on the Users page:')}{' '}
          <Link href={USERS_PATH} data-testid="security-signal-open-user-link">
            {t('pages.admin.securitySignals.respond.openUsers', 'open Users')}
          </Link>
        </Alert>
      ) : null}
      <SecuritySignalReasonDialog
        open={open !== null}
        testId="security-signal-action-dialog"
        title={open?.title ?? ''}
        body={open?.body ?? ''}
        codes={REVIEW_REASONS}
        label={reviewReasonLabel}
        confirmText={open?.label ?? ''}
        alarm={open?.alarm}
        busy={act.isPending}
        error={act.isError ? serverErrorMessage(act.error, t('pages.admin.securitySignals.respond.actionError', 'The action could not be done.')) : undefined}
        onClose={() => setOpen(null)}
        onConfirm={(code) => {
          if (open === null) return;
          const action = open.action;
          act.mutate({ action, reasonCode: code as ReviewReason, note: '' }, {
            onSuccess: () => { setOpen(null); setOpened(action === 'open_user'); },
          });
        }}
      />
    </Box>
  );
}

export function SecuritySignalTriage({ detail }: { readonly detail: SecuritySignalDetail }): ReactNode {
  const holds = useSignalActions();
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }} data-testid="security-signal-triage-panel">
      <Typography variant="bodySmall" data-testid="security-signal-triage-state" data-state={detail.triage_state}>
        {triageLabel(detail.triage_state)}
      </Typography>
      <ReviewForm signalId={detail.signal_id} current={detail.triage_state} gate={reviewGate(holds)} />
      <Actions detail={detail} />
      <SecuritySignalThrottle detail={detail} />
    </Box>
  );
}
