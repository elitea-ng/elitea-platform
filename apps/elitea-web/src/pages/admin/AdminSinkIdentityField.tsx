/**
 * The identity mode of an export sink (ADR-0058 decision 7; E4.17 issue
 * 2666, E4.13b issue 2664). Always shown, never a hidden default: the
 * deployment default is named beside the choice.
 *
 * - `identified` under a pseudonymous deployment default asks for a reason
 *   and states the permission the route checks (`security.signals.reidentify`
 *   from the person's standing roles).
 * - When the deployment's platform sinks would hold both modes, a warning
 *   says what the pseudonymous mode does not protect: `event_id`,
 *   `chain.hash`, the correlation ids and the folded ids are join keys, so a
 *   receiver that also gets an identified sink's events can put names back.
 * - The project form offers no mode above the platform ceiling.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import FormControl from '@mui/material/FormControl';
import FormControlLabel from '@mui/material/FormControlLabel';
import FormHelperText from '@mui/material/FormHelperText';
import Radio from '@mui/material/Radio';
import RadioGroup from '@mui/material/RadioGroup';

import { t } from '@/shared/i18n';

import { errorText, SinkText, type SinkFieldGroupProps } from './AdminSinkFields';
import type { IdentityMode } from './adminSinkCatalog';
import { identityModeLabel } from './securityExportCopy';

export interface SinkIdentityFieldProps extends SinkFieldGroupProps {
  /** The deployment default (administrator form) or the ceiling (project form). */
  readonly deploymentMode: IdentityMode;
  /** The change needs a reason: `identified` under a pseudonymous default. */
  readonly needsReason: boolean;
  /** The platform sinks would hold both modes after this save. */
  readonly mixed: boolean;
}

function ReidentifyNotice(): ReactNode {
  return (
    <Alert severity="info" data-testid="sink-identity-reidentify">
      {t(
        'pages.admin.sinkForm.identity.reidentify',
        'The deployment default is pseudonymous. An identified sink needs the security.signals.reidentify permission from your standing roles (an elevation does not grant it) and a reason, which is kept in the audit trail.',
      )}
    </Alert>
  );
}

function MixedWarning(): ReactNode {
  return (
    <Alert severity="warning" data-testid="sink-identity-mixed">
      {t(
        'pages.admin.sinkForm.identity.mixed',
        'The platform sinks would hold both identified and pseudonymous modes. The pseudonymous mode replaces people with per-sink pseudonyms, but event_id, chain.hash, the correlation ids and the folded ids are the same on every sink: a receiver that also gets the identified events can join them and put the names back. It protects only against a receiver with no identified source of this deployment.',
      )}
    </Alert>
  );
}

export function SinkIdentityField(props: SinkIdentityFieldProps): ReactNode {
  const { form, update, errors, profile, deploymentMode, needsReason, mixed } = props;
  const project = profile.kind === 'project';
  const help = project
    ? t('pages.admin.sinkForm.identity.ceiling', 'The platform allows project sinks up to: {{mode}}.', {
        mode: identityModeLabel(deploymentMode),
      })
    : t('pages.admin.sinkForm.identity.default', 'The deployment default is: {{mode}}.', {
        mode: identityModeLabel(deploymentMode),
      });
  const error = errorText(errors, 'identityMode');
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1.5 }}>
      <FormControl error={error !== undefined} data-testid="sink-identity-mode" data-mode={form.identityMode}>
        {/* The dialog's section heading shows the name; the group keeps it for assistive technology. */}
        <RadioGroup
          row
          aria-label={t('pages.admin.sinkForm.identity.label', 'Identity mode')}
          value={form.identityMode}
          onChange={(event) => {
            const mode = profile.identityModes.find((candidate) => candidate === event.target.value);
            if (mode !== undefined) update((previous) => ({ ...previous, identityMode: mode }));
          }}
        >
          {profile.identityModes.map((mode) => (
            <FormControlLabel
              key={mode}
              value={mode}
              control={<Radio />}
              label={identityModeLabel(mode)}
              data-testid={`sink-identity-${mode}`}
            />
          ))}
        </RadioGroup>
        <FormHelperText data-testid="sink-identity-default">{error ?? help}</FormHelperText>
      </FormControl>
      {needsReason ? <ReidentifyNotice /> : null}
      {needsReason || form.reason !== '' || (project && form.identityMode === 'identified') ? (
        <SinkText
          label={t('pages.admin.sinkForm.reason', 'Reason')}
          value={form.reason}
          onChange={(value) => update((previous) => ({ ...previous, reason: value }))}
          testId="sink-reason"
          required={needsReason}
          error={errorText(errors, 'reason')}
        />
      ) : null}
      {mixed ? <MixedWarning /> : null}
    </Box>
  );
}
