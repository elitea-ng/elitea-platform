/**
 * One security signal's detail (ADR-0058 decision 9, E5.4a, issue 2406): the
 * labels of what it is about, the actor and its role, the signal, where it
 * happened, the provenance, the envelope as stored, the contributing signals
 * of a derived signal (each opens in this drawer), the run evidence (E5.4b,
 * issue 2669, `./SecuritySignalEvidence`), the triage state with its form
 * and actions in the console (E5.5b, issue 2670, `./SecuritySignalTriage`;
 * the project view shows the state only, the triage routes are central),
 * and a link to the Audit Trail filtered by the trace id, or by the project
 * and the hour either side.
 *
 * The actor is shown as the API returns it. On the console a holder of the
 * re-identification action resolves a pseudonym with a stated reason
 * (E7.3, issue 2431, `./SecuritySignalReidentify`); the answer stays in the
 * drawer.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import LinearProgress from '@mui/material/LinearProgress';
import Link from '@mui/material/Link';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { ResizableDrawer, ResizableDrawerBody, ResizableDrawerHeader } from '@/shared/ui/ResizableDrawer';

import { useSecuritySignalDetail, type SecuritySignalDetail } from './api/securitySignalListApi';
import { SecuritySignalEvidence } from './SecuritySignalEvidence';
import { SecuritySignalReidentify } from './SecuritySignalReidentify';
import { SecuritySignalTriage } from './SecuritySignalTriage';
import { ProjectRef } from './ProjectRef';
import { envelopeFields, provenanceFields, signalFields, whereFields, type SignalField } from './securitySignalFields';
import { actorText, auditTrailHref, signalAboutLabels, triageLabel } from './securitySignalLabels';
import type { ProjectId } from '@elitea/client-core/ids';

export interface SecuritySignalDrawerProps {
  /** The signal to show, or null when the drawer is closed. */
  readonly signalId: string | null;
  /** Set for the project view: the project routes are read, never the central ones. */
  readonly projectId?: ProjectId | undefined;
  readonly onOpen: (signalId: string) => void;
  readonly onClose: () => void;
}

function Section({ title, testId, children }: { readonly title: string; readonly testId: string; readonly children: ReactNode }): ReactNode {
  return (
    <Box component="section" aria-label={title} data-testid={testId} sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }}>
      <Typography variant="labelMedium" component="h3">
        {title}
      </Typography>
      {children}
    </Box>
  );
}

function Fields({ fields, named = true }: { readonly fields: readonly SignalField[]; readonly named?: boolean }): ReactNode {
  return (
    <Box component="dl" sx={{ m: 0, display: 'grid', gridTemplateColumns: 'minmax(8rem, max-content) 1fr', columnGap: 2, rowGap: 0.5 }}>
      {fields.map((entry) => (
        <Box key={entry.key} sx={{ display: 'contents' }} data-testid={`security-signal-field-${entry.key}`}>
          <Typography variant="bodySmall" component="dt" sx={{ color: 'role.textMuted' }}>
            {entry.label}
          </Typography>
          <Typography variant="bodySmall" component="dd" sx={{ m: 0, overflowWrap: 'anywhere' }}>
            {entry.projectId === undefined ? entry.value : <ProjectRef projectId={entry.projectId} named={named} />}
          </Typography>
        </Box>
      ))}
    </Box>
  );
}

function Contributing({ ids, onOpen }: { readonly ids: readonly string[]; readonly onOpen: (id: string) => void }): ReactNode {
  return (
    <Section title={t('pages.admin.securitySignals.drawer.contributing', 'Contributing signals')} testId="security-signal-contributing">
      {ids.length === 0 ? (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {t('pages.admin.securitySignals.drawer.noContributing', 'The rule named no contributing signal.')}
        </Typography>
      ) : (
        <Box component="ul" sx={{ m: 0, pl: 2 }}>
          {ids.map((id) => (
            <li key={id}>
              <Link component="button" type="button" variant="bodySmall" onClick={() => onOpen(id)} data-testid={`security-signal-contributing-${id}`}>
                {id}
              </Link>
            </li>
          ))}
        </Box>
      )}
    </Section>
  );
}

function auditLinkText(detail: SecuritySignalDetail): string {
  return detail.correlation.trace_id
    ? t('pages.admin.securitySignals.drawer.auditByTrace', 'Open the Audit Trail for this trace')
    : t('pages.admin.securitySignals.drawer.auditByWindow', 'Open the Audit Trail around this time');
}

interface DetailBodyProps {
  readonly detail: SecuritySignalDetail;
  /** True on the console: the triage form and actions are shown. */
  readonly central: boolean;
  readonly onOpen: (id: string) => void;
}

function DetailBody({ detail, central, onOpen }: DetailBodyProps): ReactNode {
  const provenance = detail.signal.provenance;
  const labels = signalAboutLabels({
    type: detail.type,
    origin: detail.origin,
    actorRole: detail.actor.role,
    selfSupplied: provenance?.self_supplied,
  });
  return (
    <>
      <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1 }} data-testid="security-signal-labels">
        {labels.map((label) => (
          <Chip key={label.key} size="small" variant="outlined" label={label.text} data-testid={`security-signal-label-${label.key}`} />
        ))}
      </Box>
      <Section title={t('pages.admin.securitySignals.drawer.actor', 'Actor')} testId="security-signal-actor">
        <Typography variant="bodySmall" data-testid="security-signal-actor-id" data-role={detail.actor.role}>
          {actorText(detail.actor)}
        </Typography>
        {central ? <SecuritySignalReidentify detail={detail} /> : null}
      </Section>
      <Section title={t('pages.admin.securitySignals.drawer.signal', 'Signal')} testId="security-signal-signal">
        <Fields fields={signalFields(detail)} />
      </Section>
      <Section title={t('pages.admin.securitySignals.drawer.where', 'Where and when')} testId="security-signal-where">
        <Fields fields={whereFields(detail)} named={central} />
      </Section>
      <Section title={t('pages.admin.securitySignals.drawer.provenance', 'Provenance')} testId="security-signal-provenance">
        {provenance === undefined ? (
          <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
            {t('pages.admin.securitySignals.drawer.noProvenance', 'The signal names no content source.')}
          </Typography>
        ) : (
          <Fields fields={provenanceFields(provenance)} />
        )}
      </Section>
      {detail.derived ? <Contributing ids={detail.contributing_signal_ids} onOpen={onOpen} /> : null}
      <Section title={t('pages.admin.securitySignals.drawer.envelope', 'Envelope')} testId="security-signal-envelope">
        <Fields fields={envelopeFields(detail.signal)} />
      </Section>
      <Section title={t('pages.admin.securitySignals.drawer.evidence', 'Run evidence')} testId="security-signal-evidence-section">
        <SecuritySignalEvidence detail={detail} projectView={!central} />
      </Section>
      <Section title={t('pages.admin.securitySignals.drawer.triage', 'Triage')} testId="security-signal-triage">
        {central ? (
          <SecuritySignalTriage key={detail.signal_id} detail={detail} />
        ) : (
          <Typography variant="bodySmall" data-testid="security-signal-triage-state" data-state={detail.triage_state}>
            {triageLabel(detail.triage_state)}
          </Typography>
        )}
      </Section>
      <Link href={auditTrailHref(detail)} variant="bodyMedium" data-testid="security-signal-audit-link">
        {auditLinkText(detail)}
      </Link>
    </>
  );
}

function DrawerContent({ signalId, projectId, onOpen, onClose }: SecuritySignalDrawerProps & { readonly signalId: string }): ReactNode {
  const detail = useSecuritySignalDetail(signalId, projectId);
  return (
    <>
      <ResizableDrawerHeader
        title={detail.data?.type ?? t('pages.admin.securitySignals.drawer.title', 'Security signal')}
        subtitle={signalId}
        onClose={onClose}
      />
      <ResizableDrawerBody data-testid="security-signal-drawer-body">
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="security-signal-drawer" data-signal-id={signalId}>
          {detail.isPending ? <LinearProgress /> : null}
          {detail.isError ? (
            <Alert
              severity="error"
              data-testid="security-signal-drawer-error"
              action={
                <Button color="inherit" size="small" onClick={() => void detail.refetch()}>
                  {t('pages.admin.securitySignals.retry', 'Retry')}
                </Button>
              }
            >
              {t('pages.admin.securitySignals.drawer.error', 'This signal could not be read.')}
            </Alert>
          ) : null}
          {detail.data === undefined ? null : <DetailBody detail={detail.data} central={projectId === undefined} onOpen={onOpen} />}
        </Box>
      </ResizableDrawerBody>
    </>
  );
}

export function SecuritySignalDrawer({ signalId, projectId, onOpen, onClose }: SecuritySignalDrawerProps): ReactNode {
  return (
    <ResizableDrawer
      modal
      open={signalId !== null}
      onClose={() => onClose()}
      width={{ xs: '100%', md: '40rem' }}
      aria-label={t('pages.admin.securitySignals.drawer.title', 'Security signal')}
    >
      {/* Keyed on the signal, so opening signal B never shows signal A's state. */}
      {signalId === null ? null : (
        <DrawerContent key={signalId} signalId={signalId} projectId={projectId} onOpen={onOpen} onClose={onClose} />
      )}
    </ResizableDrawer>
  );
}
