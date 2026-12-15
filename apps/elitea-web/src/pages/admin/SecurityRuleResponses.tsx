/**
 * The response bindings of one rule, in its drawer (ADR-0058 decision 5,
 * E5.14c, issue 2677): bind or unbind `throttle_user` and
 * `require_approval`, each off by default, with how long it lasts and, for
 * a throttle, the request ceiling. Saving sends the rule's whole override
 * with every other value as stored.
 *
 * The section says what the engine holds to: a response never acts on a
 * person the signal names as affected, and starts only when server-origin
 * signals alone meet the threshold. A notify-only rule takes no response.
 * A caller who may only read sees the bindings without a control.
 *
 * The section is keyed on the rule id only, so the rules refetch after a
 * save does not remount it: the Saved line stays, and the form resets from
 * the rule the server answered.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import FormControlLabel from '@mui/material/FormControlLabel';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';

import { adminWritableWhen } from './adminWriteAccess';
import { useUpdateRuleResponses, type SecuritySignalResponseBindings, type SecuritySignalRule } from './api/securitySignalRulesApi';
import { RESPONSE_DURATIONS, durationText, responseKindLabel } from './securityResponsesCopy';
import { testIdPart } from './testIdPart';

type Kind = 'throttle_user' | 'require_approval';
const KINDS: readonly Kind[] = ['throttle_user', 'require_approval'];
const DEFAULT_DURATION = 3600;
const DEFAULT_RATE = 5;
const RATE_MAX = 60;

interface Binding {
  readonly on: boolean;
  readonly duration: number;
  readonly rate: string;
}

type Bindings = Readonly<Record<Kind, Binding>>;

function bindingsOf(rule: SecuritySignalRule): Bindings {
  const stored = rule.override?.responses ?? {};
  const one = (kind: Kind): Binding => {
    const b = stored[kind];
    return { on: b !== undefined, duration: b?.duration_seconds ?? DEFAULT_DURATION, rate: String(b?.requests_per_min ?? DEFAULT_RATE) };
  };
  return { throttle_user: one('throttle_user'), require_approval: one('require_approval') };
}

function rateOf(raw: string): number | undefined {
  const value = /^\d{1,2}$/.test(raw.trim()) ? Number(raw.trim()) : Number.NaN;
  return value >= 1 && value <= RATE_MAX ? value : undefined;
}

/** The bindings the form sends; undefined while a throttle's ceiling is out of bounds. */
function responsesOf(bindings: Bindings): SecuritySignalResponseBindings | undefined {
  const throttle = bindings.throttle_user;
  const rate = rateOf(throttle.rate);
  if (throttle.on && rate === undefined) return undefined;
  return {
    ...(throttle.on ? { throttle_user: { duration_seconds: throttle.duration, requests_per_min: rate ?? DEFAULT_RATE } } : {}),
    ...(bindings.require_approval.on ? { require_approval: { duration_seconds: bindings.require_approval.duration } } : {}),
  };
}

interface RowProps {
  readonly kind: Kind;
  readonly binding: Binding;
  readonly writable: boolean;
  readonly onChange: (binding: Binding) => void;
}

function BindingRow({ kind, binding, writable, onChange }: RowProps): ReactNode {
  return (
    <Box sx={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 1.5 }} data-testid={`security-rule-response-${testIdPart(kind)}`}>
      <FormControlLabel sx={{ minWidth: '12rem' }} label={responseKindLabel(kind)} control={
        <BaseSwitch checked={binding.on} disabled={!writable} onChange={(event) => onChange({ ...binding, on: event.target.checked })}
          slotProps={{ input: { 'data-testid': `security-rule-response-${testIdPart(kind)}-on` } as object }} />
      } />
      <TextField select size="small" sx={{ minWidth: '8rem' }} disabled={!writable || !binding.on} value={binding.duration}
        label={t('pages.admin.securityResponses.duration', 'For')}
        onChange={(event) => onChange({ ...binding, duration: Number(event.target.value) })}
        slotProps={{ htmlInput: { 'data-testid': `security-rule-response-${testIdPart(kind)}-duration` } }}>
        {RESPONSE_DURATIONS.map((entry) => <MenuItem key={entry} value={entry}>{durationText(entry)}</MenuItem>)}
      </TextField>
      {kind === 'throttle_user' ? (
        <TextField size="small" sx={{ maxWidth: '12rem' }} disabled={!writable || !binding.on} value={binding.rate}
          error={binding.on && rateOf(binding.rate) === undefined}
          label={t('pages.admin.securityResponses.rate', 'Requests a minute')}
          helperText={t('pages.admin.securityResponses.rateBounds', 'From 1 to 60')}
          onChange={(event) => onChange({ ...binding, rate: event.target.value })}
          slotProps={{ htmlInput: { inputMode: 'numeric', 'data-testid': `security-rule-response-${testIdPart(kind)}-rate` } }} />
      ) : null}
    </Box>
  );
}

export function SecurityRuleResponses({ rule, writable }: { readonly rule: SecuritySignalRule; readonly writable: boolean }): ReactNode {
  const update = adminWritableWhen('security-signals', writable).guard(useUpdateRuleResponses());
  const [bindings, setBindings] = useState<Bindings>(() => bindingsOf(rule));
  if (rule.notify_only) {
    return (
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="security-rule-responses-notify-only">
        {t('pages.admin.securityResponses.notifyOnly', 'This rule only notifies: it takes no response.')}
      </Typography>
    );
  }
  const responses = responsesOf(bindings);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }} data-testid="security-rule-responses">
      <Alert severity="info" data-testid="security-rule-responses-limits">
        {t('pages.admin.securityResponses.limits', 'A response acts only on the person the signal names as its subject, never on a person named as affected, and starts only when signals the platform itself recorded meet the threshold. Every response ends by itself.')}
      </Alert>
      {KINDS.map((kind) => (
        <BindingRow key={kind} kind={kind} binding={bindings[kind]} writable={writable}
          onChange={(binding) => setBindings({ ...bindings, [kind]: binding })} />
      ))}
      {update.isError ? (
        <Alert severity="error" data-testid="security-rule-responses-error">
          {serverErrorMessage(update.error, t('pages.admin.securityResponses.saveError', 'The responses could not be saved.'))}
        </Alert>
      ) : null}
      {update.isSuccess ? (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="security-rule-responses-saved">
          {t('pages.admin.securityResponses.saved', 'Saved. Every replica applies the change within 15 seconds.')}
        </Typography>
      ) : null}
      {writable ? (
        <Box>
          <Button size="small" variant="secondary" disabled={responses === undefined || update.isPending} data-testid="security-rule-responses-save"
            onClick={() => {
              if (responses !== undefined) update.mutate({ rule, responses }, { onSuccess: (saved) => setBindings(bindingsOf(saved)) });
            }}>
            {t('pages.admin.securityResponses.save', 'Save responses')}
          </Button>
        </Box>
      ) : null}
    </Box>
  );
}
