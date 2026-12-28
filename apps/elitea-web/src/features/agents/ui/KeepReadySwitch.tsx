import type { ChangeEvent, ReactNode } from 'react';
import { useCallback, useId } from 'react';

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
  /** The name of the toolkit or module, for the switch's accessible name. */
  readonly displayName: string;
  /** About how many tokens it adds to each request, from the server; absent when the server has no number. */
  readonly tokens?: number | undefined;
  /** The server has no size for it (a remote server, or a tool found late): say so rather than show nothing. */
  readonly sizeUnknown?: boolean | undefined;
  /** It is on and an entry before it has no size, so the page cannot say that it fits. */
  readonly fitUnknown?: boolean | undefined;
  /** True when it is on and does not fit the model the agent runs on. */
  readonly doesNotFit?: boolean | undefined;
  readonly disabled?: boolean | undefined;
}

export function KeepReadySwitch({
  name,
  displayName,
  checked,
  onCheckedChange,
  tokens,
  sizeUnknown,
  doesNotFit,
  fitUnknown,
  disabled,
}: KeepReadySwitchProps): ReactNode {
  const onChange = useCallback(
    (_event: ChangeEvent<HTMLInputElement>, value: boolean) => onCheckedChange(value),
    [onCheckedChange],
  );
  const descriptionId = useId();
  const hasSizeLine = sizeUnknown === true || (tokens !== undefined && tokens > 0);
  return (
    <Box
      sx={rootSx}
      data-testid={`keep-ready-${name}`}
    >
      <Box sx={rowSx}>
        <Typography
          variant="bodySmall"
          color="role.textMuted"
        >
          {t('features.agents.keepReady.label', 'Keep ready')}
        </Typography>
        <InfoTooltip
          title={t(
            'features.agents.keepReady.help',
            'Turn this on for a tool the agent uses in nearly every answer. Its instructions are then always sent to the model, so the agent can use it at once. It takes some of the space the model can read, so keep ready only what you need.',
          )}
        />
        {tokens !== undefined && tokens > 0 && sizeUnknown !== true && (
          <Typography
            variant="bodySmall"
            color="role.textMuted"
            id={`${descriptionId}-tokens`}
            data-testid={`keep-ready-${name}-tokens`}
          >
            {t('features.agents.keepReady.tokens', 'Adds about {{tokens}} tokens to every request.', { tokens })}
          </Typography>
        )}
        {sizeUnknown === true && (
          <Typography
            variant="bodySmall"
            color="role.textMuted"
            id={`${descriptionId}-tokens`}
            data-testid={`keep-ready-${name}-size-unknown`}
          >
            {t('features.agents.keepReady.sizeUnknown', 'Size unknown. The server cannot say how many tokens it adds.')}
          </Typography>
        )}
        <FormControlLabel
          control={
            <BaseSwitch
              checked={checked}
              onChange={onChange}
              disabled={disabled}
              aria-label={t('features.agents.keepReady.switchLabel', 'Keep {{name}} ready', { name: displayName })}
              aria-describedby={hasSizeLine ? `${descriptionId}-tokens` : undefined}
            />
          }
          label=""
          sx={switchSx}
        />
      </Box>
      {checked && doesNotFit !== true && fitUnknown === true && (
        <Typography
          variant="bodySmall"
          color="role.textMuted"
          data-testid={`keep-ready-${name}-fit-unknown`}
        >
          {t(
            'features.agents.keepReady.fitUnknown',
            'Whether this fits the model is not known, because a tool before it has no size.',
          )}
        </Typography>
      )}
      {checked && doesNotFit === true && (
        <Typography
          variant="bodySmall"
          color="role.textMuted"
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
