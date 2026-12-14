/**
 * The create and edit dialog of an export sink (ADR-0058 section 6), shared
 * by the administrator form (E4.17 issue 2666, `AdminSinkDialog`) and the
 * project form (E4.13b issue 2664, `pages/settings/ProjectSinkDialog`).
 *
 * Mounted while open: the form, with any secret typed into it, is dropped
 * when the dialog closes. The rules the form can tell are checked before
 * anything is sent (`adminSinkForm.validateSinkForm`) and shown beside
 * their field with the server's stable code; a route refusal is shown as
 * the caller passes it, never hidden. While the operator or the platform
 * has the sinks switched off, every field is disabled and the reason shown.
 */
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Divider from '@mui/material/Divider';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';

import { SinkAuthFields, SinkDefinitionFields, SinkFilterFields, type SinkFormUpdate } from './AdminSinkFields';
import { SinkIdentityField } from './AdminSinkIdentityField';
import { SinkSecretFields } from './AdminSinkSecretFields';
import { identityModesMixed, sinkCreateBody, sinkUpdateBody } from './adminSinkBody';
import type { IdentityMode, SinkProfile } from './adminSinkCatalog';
import {
  emptySinkForm,
  needsReidentifyReason,
  sinkFormOf,
  validateSinkForm,
  type SinkForm,
  type SinkFormContext,
  type SinkRecord,
} from './adminSinkForm';

export interface SinkFormDialogProps {
  readonly profile: SinkProfile;
  /** `undefined` creates a sink. */
  readonly record: SinkRecord | undefined;
  /** The deployment default (administrator) or the platform ceiling (project). */
  readonly deploymentMode: IdentityMode;
  /** The identity modes of the other platform sinks; `undefined` shows no mixed-mode warning. */
  readonly platformModes: readonly string[] | undefined;
  /** Why the sinks cannot be changed now (an operator or platform switch); `undefined` when they can. */
  readonly disabledReason: string | undefined;
  readonly saving: boolean;
  /** The route's refusal, as text with its stable code. */
  readonly refusal: string | undefined;
  /** A notice above the fields (the project form's receiver notice). */
  readonly notice?: ReactNode;
  readonly onClose: () => void;
  readonly onSubmit: (body: Record<string, unknown>) => void;
}

function Section({ title, children }: { readonly title: string; readonly children: ReactNode }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }}>
      <Typography variant="labelSmall" component="h3" sx={{ color: 'role.textMuted' }}>
        {title}
      </Typography>
      {children}
    </Box>
  );
}

function DisabledReason({ reason }: { readonly reason: string }): ReactNode {
  return (
    <Alert severity="warning" data-testid="sink-form-disabled">
      {reason}
    </Alert>
  );
}

export function SinkFormDialog(props: SinkFormDialogProps): ReactNode {
  const { profile, record, deploymentMode, platformModes, disabledReason, saving, refusal, notice, onClose, onSubmit } =
    props;
  // A project sink starts pseudonymous whatever the ceiling (E4.13a); an
  // administrator sink at the deployment default.
  const initialMode = profile.kind === 'project' ? 'pseudonymous' : deploymentMode;
  const [form, setForm] = useState<SinkForm>(() =>
    record === undefined ? emptySinkForm(profile, initialMode) : sinkFormOf(record, profile),
  );
  const [showErrors, setShowErrors] = useState(false);
  const update: SinkFormUpdate = (next) => setForm(next);
  const ctx: SinkFormContext = { profile, deploymentIdentityMode: deploymentMode, editing: record };
  const errors = validateSinkForm(form, ctx);
  const shown = showErrors ? errors : {};
  const editing = record !== undefined;
  const disabled = disabledReason !== undefined;
  const group = { form, update, errors: shown, profile, editing };
  const mixed = platformModes !== undefined && identityModesMixed(platformModes, form.identityMode);

  const submit = (): void => {
    if (disabled) return;
    if (Object.keys(errors).length > 0) {
      setShowErrors(true);
      return;
    }
    const now = new Date();
    onSubmit(editing ? sinkUpdateBody(form, ctx, now) : sinkCreateBody(form, ctx, now));
  };

  return (
    <BaseModal
      open
      variant="complex"
      fullscreen="wide"
      data-testid="sink-dialog"
      title={
        editing
          ? t('pages.admin.sinkForm.editTitle', 'Edit export sink {{name}}', { name: record.name })
          : t('pages.admin.sinkForm.createTitle', 'Add export sink')
      }
      onClose={onClose}
      onConfirm={submit}
      content={
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
          {disabledReason === undefined ? null : <DisabledReason reason={disabledReason} />}
          {notice}
          {refusal === undefined ? null : (
            <Alert severity="error" data-testid="sink-dialog-refusal">
              {refusal}
            </Alert>
          )}
          <Box
            component="fieldset"
            disabled={disabled}
            sx={{ border: 0, m: 0, p: 0, display: 'flex', flexDirection: 'column', gap: 3 }}
          >
            <Section title={t('pages.admin.sinkForm.sectionIdentity', 'Identity mode')}>
              <SinkIdentityField
                {...group}
                deploymentMode={deploymentMode}
                needsReason={needsReidentifyReason(form, ctx)}
                mixed={mixed}
              />
            </Section>
            <Divider />
            <Section title={t('pages.admin.sinkForm.sectionReceiver', 'Receiver')}>
              <SinkDefinitionFields {...group} />
            </Section>
            <Section title={t('pages.admin.sinkForm.sectionAuth', 'Authentication')}>
              <SinkAuthFields {...group} />
              <SinkSecretFields {...group} record={record} />
            </Section>
            <Section title={t('pages.admin.sinkForm.sectionFilter', 'Filter and content')}>
              <SinkFilterFields {...group} />
            </Section>
          </Box>
        </Box>
      }
      actions={{
        confirmText: t('pages.admin.sinkForm.save', 'Save'),
        confirming: saving,
        confirmDisabled: disabled,
      }}
    />
  );
}
