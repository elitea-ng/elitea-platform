/**
 * The run evidence of one security signal, in its drawer (ADR-0058
 * decisions 7 and 9, E5.4b, issue 2669).
 *
 * The detail carries `signal.evidence.ref` only for a caller who holds
 * runs.evidence.read on its surface; the server mints it, never this page.
 *
 *  - A member of the signal's project who reads evidence there (the
 *    project's own permission self-read says so) sees the run's step list
 *    (seq, kind, digests, sizes; never content) and opens the referenced
 *    step through the project route.
 *  - Anyone else (a Security auditor has no project membership) states a
 *    reason first and reads through the central route, which answers the
 *    referenced side of the referenced step only, and records each read.
 *
 * The membership answer comes from the self-read and never from probing a
 * project route: a refused read raises an access.authz_denied signal about
 * the viewer, so a 403 must not be how this page asks.
 *
 * Content is shown as the server serves it; an expired side shows the
 * expiry, not an error. A signal with no step (a direct /llm call, a desktop
 * local turn) shows no link and says why. The reference and the reason go in
 * request bodies, never in a URL.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';

import { usePermissionList } from '@/shared/api/generated/auth/auth';
import type { Permission } from '@/shared/api/generated/model';
import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { unwrapBody } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';

import type { SecuritySignalDetail } from './api/securitySignalListApi';
import {
  ACCESS_REASONS,
  useResolveEvidence,
  useRunSteps,
  type AccessReasonCode,
  type EvidenceReferenceContent,
} from './api/securitySignalTriageApi';
import { SecuritySignalReasonDialog } from './SecuritySignalReasonDialog';
import { SecuritySignalStepList } from './SecuritySignalStepList';
import { SIGNAL_ACTION, useSignalActions } from './securitySignalAccess';
import { accessReasonLabel, contentStatusText } from './securitySignalTriageCopy';
import { signalTime } from './securitySignalLabels';
import { hasId, type ProjectId } from '@elitea/client-core/ids';

const EVIDENCE_READ = 'runs.evidence.read';

/**
 * Whether the caller reads evidence in `projectId` as a member (the
 * self-read; a non-member gets []); undefined while the answer is pending,
 * and the link waits. The self-read cannot report a failure: the server
 * answers [] when it cannot resolve the caller's permissions, the same as
 * for a non-member. Such a member is sent down the central route, which
 * still holds them to runs.evidence.read and a stated reason, and records
 * the read: a noisier audit, never a wider one. A project-route probe would
 * be worse (a refusal raises an access.authz_denied signal about the
 * viewer), so the self-read stays the only question asked.
 */
function useMemberReadsEvidence(projectId: ProjectId | null, skip: boolean): boolean | undefined {
  const query = usePermissionList(projectId ?? '', { query: { enabled: !skip && hasId(projectId) } });
  if (skip) return true;
  // A signal of the platform names no project, so nobody reads it as a member of one.
  if (projectId === null) return false;
  if (query.data === undefined) return undefined;
  const list = unwrapBody(query.data);
  return (Array.isArray(list) ? (list as Permission[]) : []).some((entry) => entry.enabled && entry.name === EVIDENCE_READ);
}

const CONTENT_SX = {
  m: 0,
  p: 1,
  overflowX: 'auto',
  whiteSpace: 'pre-wrap',
  overflowWrap: 'anywhere',
  bgcolor: 'role.codeBg',
  color: 'role.codeText',
  borderRadius: (theme: Theme) => theme.vars.shape.radiusSm,
  typography: 'bodySmall',
} as const;

/** What the shown side is not: decoded text, the whole side, the unfiltered side. */
function ServedNotes({ answer }: { readonly answer: EvidenceReferenceContent }): ReactNode {
  const notes = [
    answer.encoding === 'base64'
      ? t('pages.admin.securitySignals.evidence.base64', 'Binary content, shown base64-encoded as stored.')
      : undefined,
    answer.truncated ? t('pages.admin.securitySignals.evidence.truncated', 'Truncated at capture: this is not the whole side.') : undefined,
    answer.filtered ? t('pages.admin.securitySignals.evidence.filtered', 'Filtered at capture: parts of the side were removed.') : undefined,
  ].filter((note): note is string => note !== undefined);
  if (notes.length === 0) return null;
  return (
    <Box component="ul" sx={{ m: 0, pl: 2 }} data-testid="security-signal-evidence-notes">
      {notes.map((note) => (
        <Typography key={note} component="li" variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {note}
        </Typography>
      ))}
    </Box>
  );
}

function Served({ answer }: { readonly answer: EvidenceReferenceContent }): ReactNode {
  if (answer.status !== 'stored' || answer.content === null) {
    const expiry =
      answer.status === 'expired' && answer.expired_at
        ? ` ${t('pages.admin.securitySignals.evidence.expiredAt', 'Expired at {{at}} ({{policy}}).', { at: signalTime(answer.expired_at), policy: answer.policy ?? '—' })}`
        : '';
    return (
      <Alert severity="info" data-testid="security-signal-evidence-unavailable" data-status={answer.status}>
        {contentStatusText(answer.status)}
        {expiry}
      </Alert>
    );
  }
  return (
    <Box data-testid="security-signal-evidence-content" data-step-id={answer.step_id} data-side={answer.side}>
      <Typography variant="labelSmall" component="p" sx={{ color: 'role.textMuted' }}>
        {t('pages.admin.securitySignals.evidence.served', 'Step {{step}}, {{side}} ({{media}}), as served', { step: answer.step_id, side: answer.side, media: answer.media_type })}
      </Typography>
      <ServedNotes answer={answer} />
      <Box component="pre" sx={CONTENT_SX}>
        {answer.content}
      </Box>
    </Box>
  );
}

function noLinkReason(detail: SecuritySignalDetail): string {
  return detail.signal.locator?.step_ref
    ? t('pages.admin.securitySignals.evidence.noRefPrepared', 'There is no evidence link for this step: your roles may not read run evidence, the step content may not be stored, or the link could not be prepared. Reopen the signal to try again.')
    : t('pages.admin.securitySignals.evidence.noStep', 'This signal names no run step (a direct /llm call or a desktop local turn), so there is no evidence to open.');
}

interface ReadProps {
  readonly detail: SecuritySignalDetail;
  readonly reference: string;
  /** undefined while membership is not known: the link is off. */
  readonly member: boolean | undefined;
  /** Whether the central read may be offered (the console's action; false in the project view). */
  readonly mayCentral: boolean;
}

function useEvidenceRead({ detail, reference, member: known, mayCentral }: ReadProps) {
  const member = known === true;
  const resolve = useResolveEvidence(member ? (detail.project_id ?? undefined) : undefined);
  const [asking, setAsking] = useState(false);
  const run = member ? (detail.correlation.execution_id ?? undefined) : undefined;
  const steps = useRunSteps(member ? (detail.project_id ?? undefined) : undefined, run);
  const read = (reasonCode: AccessReasonCode | undefined): void =>
    resolve.mutate({ reference, reasonCode }, { onSuccess: () => setAsking(false) });
  const error = resolve.isError
    ? serverErrorMessage(resolve.error, t('pages.admin.securitySignals.evidence.error', 'The step could not be read.'))
    : undefined;
  return { resolve, mayCentral, asking, setAsking, steps, read, error };
}

function EvidenceRead(props: ReadProps): ReactNode {
  const { detail } = props;
  const member = props.member === true;
  const { resolve, mayCentral, asking, setAsking, steps, read, error } = useEvidenceRead(props);
  const disabled = props.member === undefined || resolve.isPending || (!member && !mayCentral);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
      {member ? <SecuritySignalStepList steps={steps} referencedStep={detail.signal.locator?.step_ref} /> : null}
      <Box>
        <Button size="small" variant="secondary" disabled={disabled}
          data-testid="security-signal-evidence-open"
          onClick={() => (member ? read(undefined) : setAsking(true))}
        >
          {t('pages.admin.securitySignals.evidence.open', 'Open the referenced step')}
        </Button>
      </Box>
      {resolve.isPending ? <LinearProgress /> : null}
      {resolve.data === undefined ? null : <Served answer={resolve.data} />}
      {error !== undefined && !asking ? (
        <Alert severity="error" data-testid="security-signal-evidence-error">{error}</Alert>
      ) : null}
      <SecuritySignalReasonDialog
        open={asking}
        testId="security-signal-evidence-dialog"
        title={t('pages.admin.securitySignals.evidence.reasonTitle', 'Why are you reading this evidence?')}
        body={t('pages.admin.securitySignals.evidence.reasonBody', 'You are not a member of this project. The read shows the referenced step only, is recorded in the audit trail with your reason, and raises an evidence read signal.')}
        codes={ACCESS_REASONS}
        label={accessReasonLabel}
        confirmText={t('pages.admin.securitySignals.evidence.read', 'Read the step')}
        busy={resolve.isPending}
        error={error}
        onClose={() => setAsking(false)}
        onConfirm={(code) => read(code as AccessReasonCode)}
      />
    </Box>
  );
}

export interface SecuritySignalEvidenceProps {
  readonly detail: SecuritySignalDetail;
  /** The project view: the caller reads through the project routes only. */
  readonly projectView?: boolean | undefined;
}

type ReferencedProps = Omit<SecuritySignalEvidenceProps, 'projectView'> & { readonly reference: string };

/** The console's link: membership is asked here, and the central read follows the console action. */
function CentralEvidence({ detail, reference }: ReferencedProps): ReactNode {
  const member = useMemberReadsEvidence(detail.project_id, false);
  const mayCentral = useSignalActions()(SIGNAL_ACTION.evidenceRead);
  return <EvidenceRead detail={detail} reference={reference} member={member} mayCentral={mayCentral} />;
}

/**
 * The project view's link (E5.11, issue 2413): the caller reads through the
 * project routes only, so the console's capability document (a central
 * route) is never read and no central read is offered.
 */
function ProjectEvidence({ detail, reference }: ReferencedProps): ReactNode {
  return <EvidenceRead detail={detail} reference={reference} member mayCentral={false} />;
}

export function SecuritySignalEvidence({ detail, projectView }: SecuritySignalEvidenceProps): ReactNode {
  const reference = detail.signal.evidence?.ref;
  const Referenced = projectView === true ? ProjectEvidence : CentralEvidence;
  return (
    <Box data-testid="security-signal-evidence">
      {reference ? (
        <Referenced detail={detail} reference={reference} />
      ) : (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="security-signal-evidence-none">
          {noLinkReason(detail)}
        </Typography>
      )}
    </Box>
  );
}
