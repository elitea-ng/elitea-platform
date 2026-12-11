/**
 * Settings › Privacy (ADR-0058 §12, E9.6): one control, off / errors /
 * errors and performance, within what the policy allows, and the statement
 * of what a report holds and where it goes. When the policy requires or
 * forbids reporting, or the device management set the level, the control is
 * not rendered and the reason stands in its place. A level the device
 * management set (desktop `telemetry_level`, E9.13) is shown read only beside
 * "Managed by your organization".
 */
import Alert from '@mui/material/Alert';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import type { EffectiveTelemetryLevel } from '@elitea/client-core/telemetry';

import { t } from '@/shared/i18n';
import { RadioButtonGroup } from '@/shared/ui/RadioButtonGroup';

import { hiddenReasonText, levelLabel } from '../model/privacyCopy';
import { usePrivacySettings, type PrivacyState } from '../model/usePrivacySettings';
import { TelemetryStatement } from './TelemetryStatement';

function LevelControl({ state, disabled, onChange }: { readonly state: PrivacyState; readonly disabled: boolean; readonly onChange: (level: EffectiveTelemetryLevel) => void }): React.JSX.Element {
  if (state.hidden !== undefined) {
    return (
      <Stack spacing={1}>
        {state.hidden === 'managed' && (
          <Typography variant="bodyMedium" data-testid="privacy-managed-level">
            {t('features.clientTelemetry.managedLevel', 'Send error reports: {{level}}', { level: levelLabel(state.level) })}
          </Typography>
        )}
        <Alert severity="info" data-testid="privacy-hidden-reason">
          {hiddenReasonText(state.hidden)}
        </Alert>
      </Stack>
    );
  }
  return (
    <div data-testid="privacy-control">
      <RadioButtonGroup
        aria-label={t('features.clientTelemetry.controlLabel', 'Send error reports')}
        value={state.level}
        disabled={disabled}
        onChange={(value) => onChange(value as EffectiveTelemetryLevel)}
        items={state.choices.map((level) => ({ value: level, label: levelLabel(level) }))}
      />
    </div>
  );
}

export function PrivacySection(): React.JSX.Element {
  const { state, failed, saving, setLevel } = usePrivacySettings();
  return (
    <Stack spacing={2} sx={{ p: 3, maxWidth: '47.5rem' }} data-testid="settings-privacy">
      <Typography component="h2" variant="headingSmall">
        {t('features.clientTelemetry.title', 'Error reports')}
      </Typography>
      {state !== undefined && <LevelControl state={state} disabled={saving} onChange={setLevel} />}
      {failed && (
        <Alert severity="warning" data-testid="privacy-failed">
          {t('features.clientTelemetry.failed', 'The setting could not be read or saved. Try again later.')}
        </Alert>
      )}
      <TelemetryStatement />
    </Stack>
  );
}
