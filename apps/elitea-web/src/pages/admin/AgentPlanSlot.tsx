/**
 * Admin › the secret a step of an agent's plan waits for (ADR-0064 section 6,
 * issue 3824), at `/plans/$planId/slots/$step`: the link an agent gives its
 * person. The agent never sees the value.
 *
 * The person types the secret, or names one that is stored already where the
 * setting takes that. The value waits, sealed, until the plan is applied; the
 * page shows a fingerprint and never the value.
 */
import { useState, type ReactNode } from 'react';

import { Link as RouterLink, useParams } from '@tanstack/react-router';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import FormControlLabel from '@mui/material/FormControlLabel';
import LinearProgress from '@mui/material/LinearProgress';
import Link from '@mui/material/Link';
import Paper from '@mui/material/Paper';
import Radio from '@mui/material/Radio';
import RadioGroup from '@mui/material/RadioGroup';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { reauthenticationUrl, recentSignInRequest } from '@/shared/api/auth/reauthentication';
import type { AgentPlanSlotPage } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { StatusChip } from '@/shared/ui/status-chip';
import { DrawerPage } from '@/shared/ui/settings/DrawerPage';

import { agentPlanFailure } from './api/adminAgentPlanApi';
import { useAgentPlanSlot, useEmptyAgentPlanSlot, useFillAgentPlanSlot } from './api/adminAgentPlanSlotApi';
import { formatTimestamp } from './auditFormat';

type Source = 'secret' | 'reference';

/**
 * A refused write. A slot of a critical step needs a recent sign-in: the link
 * starts it and comes back to this page. The typed secret is not kept.
 */
function SlotFailure({ error }: { readonly error: unknown }): ReactNode {
  const asked = recentSignInRequest(error);
  const url = asked === null ? null : reauthenticationUrl(asked, window.location.pathname);
  return (
    <Alert
      severity="error"
      data-testid="agent-slot-error"
      action={
        url === null ? undefined : (
          <Button color="inherit" size="small" href={url} data-testid="agent-slot-sign-in">
            {t('pages.admin.agentPlanSlot.signIn', 'Sign in again')}
          </Button>
        )
      }
    >
      {url === null
        ? agentPlanFailure(error)
        : t(
            'pages.admin.agentPlanSlot.signInFirst',
            'This step needs a recent sign-in. Sign in again, then enter the secret again: it was not kept.',
          )}
    </Alert>
  );
}

interface SlotFormProps {
  readonly planId: string;
  readonly page: AgentPlanSlotPage;
}

function SourceChoice({ source, onChange }: { readonly source: Source; readonly onChange: (next: Source) => void }) {
  return (
    <RadioGroup
      value={source}
      onChange={(event) => onChange(event.target.value === 'reference' ? 'reference' : 'secret')}
      aria-label={t('pages.admin.agentPlanSlot.source', 'Where the secret comes from')}
    >
      <FormControlLabel
        value="secret"
        control={<Radio size="small" />}
        label={t('pages.admin.agentPlanSlot.source.type', 'Enter a secret')}
      />
      <FormControlLabel
        value="reference"
        control={<Radio size="small" />}
        label={t('pages.admin.agentPlanSlot.source.stored', 'Use a secret that is stored already')}
      />
    </RadioGroup>
  );
}

function SlotForm({ planId, page }: SlotFormProps) {
  const { slot } = page;
  const [source, setSource] = useState<Source>('secret');
  const [text, setText] = useState('');
  const fill = useFillAgentPlanSlot(planId, slot.step);
  const stored = source === 'reference';
  const submit = () => {
    const value = text.trim();
    // Cleared at once: the field does not hold the secret while the request runs.
    setText('');
    // The mutation keeps what it sent until it is reset.
    fill.mutate(stored ? { reference: value } : { secret: value }, { onSuccess: () => fill.reset() });
  };
  return (
    <Stack
      component="form"
      spacing={2}
      sx={{ maxWidth: '40rem' }}
      onSubmit={(event) => {
        event.preventDefault();
        if (text.trim() !== '') submit();
      }}
    >
      {slot.takes_reference ? (
        <SourceChoice
          source={source}
          onChange={(next) => {
            setSource(next);
            setText('');
          }}
        />
      ) : null}
      <TextField
        fullWidth
        size="small"
        type={stored ? 'text' : 'password'}
        label={stored ? t('pages.admin.agentPlanSlot.name', 'Name of the stored secret') : slot.label}
        value={text}
        onChange={(event) => setText(event.target.value)}
        slotProps={{
          htmlInput: { autoComplete: stored ? 'off' : 'new-password', spellCheck: false, 'data-testid': 'agent-slot-value' },
        }}
      />
      {fill.isError ? <SlotFailure error={fill.error} /> : null}
      <Box>
        <Button
          type="submit"
          variant="elitea"
          color="primary"
          disabled={text.trim() === '' || fill.isPending}
          data-testid="agent-slot-save"
        >
          {slot.filled
            ? t('pages.admin.agentPlanSlot.replace', 'Replace the secret')
            : t('pages.admin.agentPlanSlot.save', 'Save for this plan')}
        </Button>
      </Box>
    </Stack>
  );
}

/** What waits in the slot: its fingerprint, never its value. */
function SlotState({ planId, page }: SlotFormProps) {
  const empty = useEmptyAgentPlanSlot(planId, page.slot.step);
  const { slot } = page;
  if (!slot.filled) return null;
  return (
    <Stack spacing={1}>
      <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, alignItems: 'center' }}>
        <StatusChip tone="success" label={t('pages.admin.agentPlanSlot.set', 'Set')} data-testid="agent-slot-set" />
        <Typography variant="bodyMedium" sx={{ overflowWrap: 'anywhere' }} data-testid="agent-slot-fingerprint">
          {t('pages.admin.agentPlanSlot.fingerprint', 'Fingerprint {{fingerprint}}, entered {{when}}', {
            fingerprint: slot.fingerprint,
            when: slot.changed_at === null ? '—' : formatTimestamp(slot.changed_at),
          })}
        </Typography>
        <Button
          variant="elitea"
          color="tertiary"
          disabled={empty.isPending}
          onClick={() => empty.mutate(undefined)}
          data-testid="agent-slot-clear"
        >
          {t('pages.admin.agentPlanSlot.clear', 'Delete it')}
        </Button>
      </Box>
      {empty.isError ? <SlotFailure error={empty.error} /> : null}
    </Stack>
  );
}

/** The next empty slot, or the way back to the plan. */
function SlotNext({ planId, page }: SlotFormProps) {
  const next = page.open_slots.find((step) => step !== page.slot.step);
  return (
    <Stack spacing={1}>
      {page.open_slots.length === 0 ? (
        <Alert severity="success" data-testid="agent-slot-complete">
          {t(
            'pages.admin.agentPlanSlot.complete',
            'Every secret of this plan is entered. Open the plan to see what it asks of you now.',
          )}
        </Alert>
      ) : null}
      {next === undefined || !page.slot.filled ? null : (
        <Link component={RouterLink} color="inherit" to={`/plans/${planId}/slots/${String(next)}`} data-testid="agent-slot-next">
          {t('pages.admin.agentPlanSlot.next', 'Enter the secret of step {{step}}', { step: next + 1 })}
        </Link>
      )}
      <Link component={RouterLink} color="inherit" to={`/plans/${planId}`} data-testid="agent-slot-plan">
        {t('pages.admin.agentPlanSlot.plan', 'Open the plan')}
      </Link>
    </Stack>
  );
}

function SlotBody({ planId, step }: { readonly planId: string; readonly step: number }): ReactNode {
  const slot = useAgentPlanSlot(planId, step);
  if (slot.data === undefined) {
    return slot.isPending ? (
      <LinearProgress />
    ) : (
      <Alert severity="error" data-testid="agent-slot-load-error">
        {agentPlanFailure(slot.error)}
      </Alert>
    );
  }
  const page = slot.data;
  return (
    <Stack spacing={3}>
      <Paper variant="outlined" sx={{ padding: 2 }} data-testid="agent-slot-summary">
        <Stack spacing={2}>
          <Typography variant="headingSmall" component="h2" sx={{ overflowWrap: 'anywhere' }}>
            {page.plan_summary}
          </Typography>
          <Typography variant="bodyMedium" component="p" sx={{ overflowWrap: 'anywhere' }}>
            {t('pages.admin.agentPlanSlot.step', 'Step {{step}}: {{summary}}', { step: step + 1, summary: page.step_summary })}
          </Typography>
          <Alert severity="info">
            {t(
              'pages.admin.agentPlanSlot.notice',
              'Your agent never sees this secret. It waits encrypted, and changes nothing until the plan is applied. It is deleted if you discard the plan, or if the plan fails or expires ({{when}}).',
              { when: formatTimestamp(page.expires_at) },
            )}
          </Alert>
        </Stack>
      </Paper>
      <SlotState planId={planId} page={page} />
      <SlotForm planId={planId} page={page} />
      <SlotNext planId={planId} page={page} />
    </Stack>
  );
}

export function AdminAgentPlanSlot(): ReactNode {
  // The route's two parameters (`router.tsx`).
  const { planId, step } = useParams({ strict: false }) as { readonly planId?: string; readonly step?: string };
  return (
    <DrawerPage sx={{ padding: { xs: 2, sm: 3 }, gap: 2 }} data-testid="agent-slot">
      <Typography variant="headingLarge" component="h1">
        {t('pages.admin.agentPlanSlot.title', 'Secret for a plan')}
      </Typography>
      {planId === undefined ? null : <SlotBody key={`${planId}:${step ?? ''}`} planId={planId} step={Number(step)} />}
    </DrawerPage>
  );
}
