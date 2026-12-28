import type { ChangeEvent, ReactNode } from 'react';
import { useCallback } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';
import { InfoTooltip } from '@/shared/ui/InfoTooltip';

/**
 * The "Keep ready" switch of one toolkit or module of an agent (ADR-0073).
 *
 * For people who are not engineers: what it is good for (a tool the agent
 * uses in nearly every answer) and what it costs (space the model could use
 * to read more). The cost is the server's number, shown as "about"; the
 * warning appears when the page knows the tool does not fit the chosen model.
 */
export interface KeepReadySwitchProps {
  /** Keys the test id: the toolkit's or module's own name. */
  readonly name: string;
  readonly checked: boolean;
  readonly onCheckedChange: (checked: boolean) => void;
  /** About how many tokens it adds to each request, from the server; absent when the server has no number. */
  readonly tokens?: number | undefined;
  /** True when it is on and does not fit the model the agent runs on. */
  readonly doesNotFit?: boolean | undefined;
  readonly disabled?: boolean | undefined;
}

export function KeepReadySwitch({ name, checked, onCheckedChange, tokens, doesNotFit, disabled }: KeepReadySwitchProps): ReactNode {
  const onChange = useCallback(
    (_event: ChangeEvent<HTMLInputElement>, value: boolean) => onCheckedChange(value),
    [onCheckedChange],
  );
  return (
    <Box
      sx={rootSx}
      data-testid={`keep-ready-${name}`}
    >
      <Box sx={rowSx}>
        <Typography
          variant="bodySmall"
          color="text.secondary"
        >
          {t('features.agents.keepReady.label', 'Keep ready')}
        </Typography>
        <InfoTooltip
          title={t(
            'features.agents.keepReady.help',
            'Turn this on for a tool the agent uses in nearly every answer. Its instructions are then always sent to the model, so the agent can use it at once. It takes some of the space the model can read, so keep ready only what you need.',
          )}
        />
        {tokens !== undefined && tokens > 0 && (
          <Typography
            variant="bodySmall"
            color="text.secondary"
            data-testid={`keep-ready-${name}-tokens`}
          >
            {t('features.agents.keepReady.tokens', 'Adds about {{tokens}} tokens to every request.', { tokens })}
          </Typography>
        )}
        <FormControlLabel
          control={
            <BaseSwitch
              checked={checked}
              onChange={onChange}
              disabled={disabled}
            />
          }
          label=""
          sx={switchSx}
        />
      </Box>
      {checked && doesNotFit === true && (
        <Typography
          variant="bodySmall"
          color="text.secondary"
          role="alert"
          data-testid={`keep-ready-${name}-warning`}
        >
          {t(
            'features.agents.keepReady.doesNotFit',
            'This does not fit the model you chose together with what is kept ready before it. It will be left out and sent only when the agent asks for it.',
          )}
        </Typography>
      )}
    </Box>
  );
}

const rootSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 0.5, paddingTop: 0.5 };

const rowSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' };

const switchSx: SxProps<Theme> = { margin: 0, marginLeft: 'auto' };
