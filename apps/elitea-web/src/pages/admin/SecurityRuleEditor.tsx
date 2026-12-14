/**
 * The editor of one correlation rule, in its drawer (E5.13c, issue 2675):
 * on or off, the threshold, the window and the minimum confidence, each blank
 * for the code default, and Reset to default. A change that weakens detection
 * says, before it is saved, that it raises `platform.control_disabled`.
 *
 * Dry run (E5.15, issue 2417) replays the form's values over the stored
 * signals before they are saved (`./SecurityRuleDryRun`).
 *
 * The form is shown only to a caller who may change rules
 * (`rulesWritable`); every mutation is also wrapped in the write guard, so
 * nothing is sent without it. There is no delete control.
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
import { useAdminConsole } from './api/adminConsoleApi';
import {
  useResetSecuritySignalRule,
  useUpdateSecuritySignalRule,
  type SecuritySignalRule,
} from './api/securitySignalRulesApi';
import { SecurityRuleDryRun } from './SecurityRuleDryRun';
import { weakeningText } from './securityRulesCopy';
import {
  draftOf,
  draftWeakens,
  formChanged,
  formOf,
  formProblems,
  resetWeakens,
  RULE_CONFIDENCES,
  rulesWritable,
  windowText,
  type RuleForm,
  type WeakeningKind,
} from './securityRulesModel';
import { confidenceLabel } from './securitySignalLabels';

const ITEM = 'security-signals';

/** The warning of a change that weakens detection: one line per kind. */
export function WeakeningWarning({ kinds, testId }: { readonly kinds: readonly WeakeningKind[]; readonly testId: string }): ReactNode {
  if (kinds.length === 0) return null;
  return (
    <Alert severity="warning" data-testid={testId}>
      {t(
        'pages.admin.securityRules.weaken.lead',
        'This change weakens detection and raises a platform.control_disabled signal for each of:',
      )}
      <Box component="ul" sx={{ m: 0, pl: 2 }}>
        {kinds.map((kind) => (
          <li key={kind} data-kind={kind}>
            {weakeningText(kind)}
          </li>
        ))}
      </Box>
    </Alert>
  );
}

function defaultHint(text: string): string {
  return t('pages.admin.securityRules.defaultHint', 'Blank: the default, {{value}}', { value: text });
}

interface FieldsProps {
  readonly rule: SecuritySignalRule;
  readonly form: RuleForm;
  readonly problems: readonly string[];
  readonly onChange: (form: RuleForm) => void;
}

function Fields({ rule, form, problems, onChange }: FieldsProps): ReactNode {
  const { bounds, defaults } = rule;
  return (
    <>
      <FormControlLabel
        control={
          <BaseSwitch checked={form.enabled} onChange={(event) => onChange({ ...form, enabled: event.target.checked })}
            slotProps={{ input: { 'data-testid': 'security-rule-enabled' } as object }} />
        }
        label={t('pages.admin.securityRules.field.enabled', 'Rule is on')}
      />
      <TextField size="small" label={t('pages.admin.securityRules.field.threshold', 'Threshold')} value={form.threshold}
        error={problems.includes('threshold')}
        helperText={problems.includes('threshold')
          ? t('pages.admin.securityRules.field.thresholdBounds', 'A whole number from {{min}} to {{max}}', { min: bounds.min_threshold, max: bounds.max_threshold })
          : defaultHint(String(defaults.threshold))}
        onChange={(event) => onChange({ ...form, threshold: event.target.value })}
        slotProps={{ htmlInput: { inputMode: 'numeric', 'data-testid': 'security-rule-threshold' } }}
      />
      <TextField size="small" label={t('pages.admin.securityRules.field.window', 'Window, in minutes')} value={form.windowMinutes}
        error={problems.includes('window')}
        helperText={problems.includes('window')
          ? t('pages.admin.securityRules.field.windowBounds', 'Whole minutes from {{min}} to {{max}}', { min: bounds.min_window_seconds / 60, max: bounds.max_window_seconds / 60 })
          : defaultHint(windowText(defaults.window_seconds))}
        onChange={(event) => onChange({ ...form, windowMinutes: event.target.value })}
        slotProps={{ htmlInput: { inputMode: 'numeric', 'data-testid': 'security-rule-window' } }}
      />
      <TextField select size="small" label={t('pages.admin.securityRules.field.confidence', 'Minimum confidence')} value={form.minConfidence}
        helperText={defaultHint(confidenceLabel(defaults.min_confidence))}
        onChange={(event) => onChange({ ...form, minConfidence: event.target.value })}
        slotProps={{ htmlInput: { 'data-testid': 'security-rule-confidence' } }}
      >
        <MenuItem value="">{t('pages.admin.securityRules.field.confidenceDefault', 'Default')}</MenuItem>
        {RULE_CONFIDENCES.map((entry) => (
          <MenuItem key={entry} value={entry}>{confidenceLabel(entry)}</MenuItem>
        ))}
      </TextField>
    </>
  );
}

/** The write guard of the editor: the same answer that shows it. */
function useRulesGuard() {
  return adminWritableWhen(ITEM, rulesWritable(useAdminConsole()));
}

interface ResetControlProps {
  readonly rule: SecuritySignalRule;
  /** The rule as the reset left it: the form starts again from it. */
  readonly onReset: (rule: SecuritySignalRule) => void;
}

function ResetControl({ rule, onReset }: ResetControlProps): ReactNode {
  const reset = useRulesGuard().guard(useResetSecuritySignalRule());
  const weakens = resetWeakens(rule);
  const error = reset.isError
    ? serverErrorMessage(reset.error, t('pages.admin.securityRules.resetError', 'The rule could not be reset.'))
    : undefined;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
      <WeakeningWarning kinds={rule.override === null ? [] : weakens} testId="security-rule-reset-warning" />
      <Box>
        <Button size="small" variant="secondary" disabled={rule.override === null || reset.isPending}
          data-testid="security-rule-reset" onClick={() => reset.mutate(rule.rule_id, { onSuccess: onReset })}>
          {t('pages.admin.securityRules.reset', 'Reset to default')}
        </Button>
      </Box>
      {error === undefined ? null : <Alert severity="error" data-testid="security-rule-reset-error">{error}</Alert>}
    </Box>
  );
}

/**
 * The rule editor. It is keyed on the rule only (the drawer), so a save that
 * refetches the list keeps it mounted and its "Saved" line shows; the form
 * then equals what the server holds, and Save is off until the next change.
 * A reset starts the form again from the rule it returns.
 */
export function SecurityRuleEditor({ rule }: { readonly rule: SecuritySignalRule }): ReactNode {
  const update = useRulesGuard().guard(useUpdateSecuritySignalRule());
  const [form, setForm] = useState<RuleForm>(() => formOf(rule));
  const problems = formProblems(rule, form);
  const changed = formChanged(rule, form);
  const weakens = problems.length === 0 ? draftWeakens(rule, draftOf(rule, form)) : [];
  const error = update.isError
    ? serverErrorMessage(update.error, t('pages.admin.securityRules.saveError', 'The rule could not be saved.'))
    : undefined;
  const edit = (next: RuleForm): void => {
    if (update.isSuccess || update.isError) update.reset();
    setForm(next);
  };
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="security-rule-editor">
      <Box component="form" sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }} data-testid="security-rule-form"
        onSubmit={(event) => {
          event.preventDefault();
          if (problems.length > 0 || !changed || update.isPending) return;
          update.mutate({ rule, draft: draftOf(rule, form) });
        }}
      >
        <Fields rule={rule} form={form} problems={problems} onChange={edit} />
        <WeakeningWarning kinds={changed ? weakens : []} testId="security-rule-weakening" />
        {error === undefined ? null : <Alert severity="error" data-testid="security-rule-save-error">{error}</Alert>}
        {update.isSuccess ? (
          <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="security-rule-saved">
            {t('pages.admin.securityRules.saved', 'Saved. Every replica applies the change within 15 seconds.')}
          </Typography>
        ) : null}
        <Box>
          <Button type="submit" size="small" disabled={problems.length > 0 || !changed || update.isPending} data-testid="security-rule-save">
            {t('pages.admin.securityRules.save', 'Save')}
          </Button>
        </Box>
      </Box>
      <SecurityRuleDryRun rule={rule} draft={problems.length === 0 ? draftOf(rule, form) : undefined} />
      <ResetControl rule={rule} onReset={(next) => edit(formOf(next))} />
    </Box>
  );
}
