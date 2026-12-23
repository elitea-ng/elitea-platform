/**
 * Settings › General › "Evaluate agents from chat history" (ADR-0040
 * Amendment 1, issue 4129): the project's consent that lets monitoring read
 * the chat turns of its watched agents. Off until a project admin agrees;
 * agreeing is possible only while the platform setting is on, withdrawing
 * always is, and a withdrawal stops the next read. The server decides all of
 * it (the consent route accepts a browser session only): this card shows the
 * state and sends the choice.
 *
 * Shown to anyone who may read the monitoring list; only a project admin can
 * change the switch.
 */
import type { ReactNode } from 'react';
import { useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';

import { monitoringError } from '../lib/monitoring';
import { useMonitoringActions, useMonitoringOverview } from '../model/useAgentMonitoring';

export interface MonitoringConsentCardProps {
  readonly projectId: string;
}

export function MonitoringConsentCard({ projectId }: MonitoringConsentCardProps): ReactNode {
  const overview = useMonitoringOverview(projectId);
  const { consent } = useMonitoringActions(projectId);
  const [refusal, setRefusal] = useState<string | undefined>(undefined);
  if (overview.isPending || overview.isError) return null;
  const data = overview.data;
  // On means "chat history is being read under this consent now". A grant given before the platform setting was last
  // turned on still stands as the newest decision but counts for nothing, so it shows as off and can be given again.
  const granted = data.consent.active;
  const canTurnOn = data.platform_enabled;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }} data-testid="agent-monitoring-consent">
      <FormControlLabel
        control={
          <BaseSwitch
            checked={granted}
            disabled={!data.can_consent || consent.isPending || (!granted && !canTurnOn)}
            onChange={(event) => {
              setRefusal(undefined);
              consent.mutate(event.target.checked, { onError: (error) => setRefusal(monitoringError(error)) });
            }}
            aria-label={t('features.agentMonitoring.consent.label', 'Evaluate agents from chat history')}
            data-testid="agent-monitoring-consent-switch"
          />
        }
        label={t('features.agentMonitoring.consent.label', 'Evaluate agents from chat history')}
      />
      <Typography variant="bodySmall" color="role.textMuted">
        {t(
          'features.agentMonitoring.consent.help',
          'When on, the agents you choose to watch are scored from their real chats. Secrets, email addresses, phone numbers, card numbers and bank account numbers are masked before anything is judged or kept. Names and postal addresses are NOT masked: the judge model can see them. Only a person who may read evidence sees any text. Turn it off at any time: the next evaluation reads nothing.',
        )}
      </Typography>
      {canTurnOn ? null : (
        <Typography variant="bodySmall" color="role.textMuted" data-testid="agent-monitoring-consent-platform-off">
          {t('features.agentMonitoring.consent.platformOff', 'Monitoring of chat history is off on this platform, so it cannot be turned on.')}
        </Typography>
      )}
      {data.can_consent ? null : (
        <Typography variant="bodySmall" color="role.textMuted">
          {t('features.agentMonitoring.consent.adminOnly', 'Only a project admin can change this.')}
        </Typography>
      )}
      {refusal === undefined ? null : (
        <Alert severity="error" role="alert" data-testid="agent-monitoring-consent-refusal">
          {refusal}
        </Alert>
      )}
    </Box>
  );
}
