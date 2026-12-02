/**
 * The outcome of a break-glass review (ADR-0059 decision 5, "Review after
 * use"; R3.11, issue 2542): the provisional grants with a confirm control
 * each, `justified` or `unauthorized`, a note and, after a sealed sign-in,
 * whether a replacement credential was issued.
 *
 * Who may record it is the server's decision (the reviewers recorded when
 * the elevation ended): the form is enabled when the review says
 * `can_review`, and never compares user ids. The holder, the requester and
 * the approver are refused the review itself (`elevation_reviewer_involved`),
 * so for them the page shows the form disabled with the reason.
 *
 * `unauthorized` confirms nothing: choosing it turns the confirm controls off
 * and clears them, and the server refuses `confirm_grant_ids` with it.
 *
 * It is the one write a security auditor has (the auditor walk of R3.4b).
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import FormControl from '@mui/material/FormControl';
import FormControlLabel from '@mui/material/FormControlLabel';
import FormLabel from '@mui/material/FormLabel';
import Radio from '@mui/material/Radio';
import RadioGroup from '@mui/material/RadioGroup';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import type { ElevationProvisionalGrant, ElevationReviewInput } from '@/shared/api/generated/model';
import { elevationReviewInputNoteMax } from '@/shared/api/generated/model/elevationReviewInput.zod';
import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';

import { useAdminWriteControl } from './adminWriteAccess';
import { formatTimestamp } from './auditFormat';
import { reviewOutcomeLabel } from './breakGlassReviewCopy';

type Outcome = '' | 'justified' | 'unauthorized';

const OUTCOMES = ['justified', 'unauthorized'] as const;
type Replacement = '' | 'yes' | 'no';

export interface BreakGlassReviewFormProps {
  /** The provisional grants; `undefined` when the review could not be read, so none are claimed. */
  readonly grants: readonly ElevationProvisionalGrant[] | undefined;
  /** The elevation came from a sealed sign-in: the review says whether a replacement was issued. */
  readonly sealed: boolean;
  /** Why the caller cannot record the review, or `undefined` when they can. */
  readonly blocked: string | undefined;
  readonly busy: boolean;
  readonly error: string | undefined;
  readonly onSubmit: (body: ElevationReviewInput) => void;
}

function grantText(grant: ElevationProvisionalGrant): string {
  const person = grant.person.name || grant.person.email;
  const what =
    grant.kind === 'membership'
      ? t('pages.admin.breakGlass.review.grantMembership', 'project {{project}} as {{role}}', {
          project: grant.project_id ?? '—',
          role: grant.project_role ?? '—',
        })
      : t('pages.admin.breakGlass.review.grantRole', 'the {{role}} role', { role: grant.role ?? '—' });
  return t('pages.admin.breakGlass.review.grant', '{{person}}: {{what}}, given by {{by}} on {{at}}', {
    person,
    what,
    by: grant.granted_by.name || grant.granted_by.email,
    at: formatTimestamp(grant.granted_at),
  });
}

interface GrantsProps {
  readonly grants: readonly ElevationProvisionalGrant[];
  readonly confirmed: ReadonlySet<string>;
  readonly disabled: boolean;
  readonly onToggle: (id: string, on: boolean) => void;
}

function ProvisionalGrants({ grants, confirmed, disabled, onToggle }: GrantsProps): ReactNode {
  return (
    <Stack spacing={1} component="section" data-testid="break-glass-review-grants">
      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.breakGlass.review.grants', 'Provisional grants')}
      </Typography>
      <Typography variant="bodySmall" color="role.text">
        {grants.length === 0
          ? t('pages.admin.breakGlass.review.noGrants', 'The holder gave no role or membership to anyone under the elevation.')
          : t(
              'pages.admin.breakGlass.review.grantsHelp',
              'Roles and memberships the holder gave under the elevation. They ended with it; a confirmed one becomes standing, written by you.',
            )}
      </Typography>
      {grants.map((grant) => (
        <Box key={grant.id} data-testid="break-glass-review-grant" data-grant-id={grant.id}>
          {grant.confirmed_at === null ? (
            <FormControlLabel
              control={
                <BaseCheckbox
                  checked={confirmed.has(grant.id)}
                  disabled={disabled}
                  onChange={(event) => onToggle(grant.id, event.target.checked)}
                  slotProps={{ input: { 'aria-label': grantText(grant) } }}
                  data-testid="break-glass-review-grant-confirm"
                />
              }
              label={grantText(grant)}
            />
          ) : (
            <Typography variant="bodyMedium" data-testid="break-glass-review-grant-confirmed">
              {t('pages.admin.breakGlass.review.grantConfirmed', '{{grant}}. Confirmed by {{by}}.', {
                grant: grantText(grant),
                by: grant.confirmed_by?.name ?? '—',
              })}
            </Typography>
          )}
        </Box>
      ))}
    </Stack>
  );
}

function ReplacementChoice({ value, disabled, onChange }: { readonly value: Replacement; readonly disabled: boolean; readonly onChange: (value: Replacement) => void }) {
  return (
    <FormControl disabled={disabled}>
      <FormLabel id="break-glass-review-replacement-label">
        {t('pages.admin.breakGlass.review.replacement', 'Was a replacement sealed credential issued?')}
      </FormLabel>
      <RadioGroup
        row
        aria-labelledby="break-glass-review-replacement-label"
        value={value}
        onChange={(event) => onChange(event.target.value as Replacement)}
        data-testid="break-glass-review-replacement-choice">
        <FormControlLabel value="yes" control={<Radio />} label={t('pages.admin.breakGlass.review.yes', 'Yes')} />
        <FormControlLabel value="no" control={<Radio />} label={t('pages.admin.breakGlass.review.no', 'No')} />
      </RadioGroup>
    </FormControl>
  );
}

function bodyOf(outcome: Exclude<Outcome, ''>, note: string, sealed: boolean, replacement: Replacement, confirmed: ReadonlySet<string>): ElevationReviewInput {
  const trimmed = note.trim();
  return {
    outcome,
    ...(trimmed === '' ? {} : { note: trimmed }),
    ...(sealed ? { replacement_issued: replacement === 'yes' } : {}),
    ...(outcome === 'justified' && confirmed.size > 0 ? { confirm_grant_ids: [...confirmed] } : {}),
  };
}

export function BreakGlassReviewForm({ grants, sealed, blocked, busy, error, onSubmit }: BreakGlassReviewFormProps): ReactNode {
  const control = useAdminWriteControl();
  const [outcome, setOutcome] = useState<Outcome>('');
  const [note, setNote] = useState('');
  const [replacement, setReplacement] = useState<Replacement>('');
  const [confirmed, setConfirmed] = useState<ReadonlySet<string>>(new Set());
  const disabled = blocked !== undefined || control.disabled || busy;
  const ready = !disabled && outcome !== '' && (!sealed || replacement !== '');
  const choose = (next: Outcome): void => {
    setOutcome(next);
    // An unauthorized review confirms nothing.
    if (next === 'unauthorized') setConfirmed(new Set());
  };
  const toggle = (id: string, on: boolean): void => {
    const next = new Set(confirmed);
    if (on) next.add(id);
    else next.delete(id);
    setConfirmed(next);
  };
  const submit = (event: { preventDefault: () => void }): void => {
    event.preventDefault();
    if (!ready) return;
    onSubmit(bodyOf(outcome, note, sealed, replacement, confirmed));
  };
  return (
    <Box component="form" noValidate onSubmit={submit} data-testid="break-glass-review-form">
      <Stack spacing={2} sx={{ maxWidth: '48rem' }}>
        {grants === undefined ? null : (
          <ProvisionalGrants grants={grants} confirmed={confirmed} disabled={disabled || outcome === 'unauthorized'} onToggle={toggle} />
        )}
        <Typography variant="headingSmall" component="h2">
          {t('pages.admin.breakGlass.review.outcome', 'Outcome')}
        </Typography>
        {blocked === undefined ? null : (
          <Alert severity="info" data-testid="break-glass-review-blocked">
            {blocked}
          </Alert>
        )}
        <FormControl disabled={disabled}>
          <RadioGroup
            aria-label={t('pages.admin.breakGlass.review.outcome', 'Outcome')}
            value={outcome}
            onChange={(event) => choose(event.target.value as Outcome)}
            data-testid="break-glass-review-outcome">
            {OUTCOMES.map((value) => (
              <FormControlLabel key={value} value={value} control={<Radio />} label={reviewOutcomeLabel(value)} />
            ))}
          </RadioGroup>
        </FormControl>
        <TextField
          multiline
          minRows={3}
          size="small"
          disabled={disabled}
          label={t('pages.admin.breakGlass.review.note', 'Note')}
          helperText={t('pages.admin.breakGlass.review.noteHelp', 'Kept with the review only, never in a security event.')}
          value={note}
          onChange={(event) => setNote(event.target.value.slice(0, elevationReviewInputNoteMax))}
          slotProps={{ htmlInput: { 'data-testid': 'break-glass-review-note' } }}
        />
        {sealed ? <ReplacementChoice value={replacement} disabled={disabled} onChange={setReplacement} /> : null}
        {error === undefined ? null : (
          <Alert severity="error" data-testid="break-glass-review-error">
            {error}
          </Alert>
        )}
        <Box>
          <Button
            type="submit"
            variant="elitea"
            color="primary"
            disabled={!ready}
            title={control.reason}
            data-testid="break-glass-review-submit">
            {t('pages.admin.breakGlass.review.submit', 'Record the review')}
          </Button>
        </Box>
      </Stack>
    </Box>
  );
}
