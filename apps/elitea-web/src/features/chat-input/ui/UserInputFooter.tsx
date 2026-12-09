import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { StopIcon } from '@/shared/ui/icons/stop-icon';
import { ComposerSendButton } from '@/shared/ui/native-composer';

import type { UserInputSendControlSlotProps, UserInputSlotProps, UserInputSlots } from './UserInput.types';
import type { UserInputStyles } from './UserInput.styles';
import { stopIconStyle } from './UserInput.styles';
import { UploadProgressIndicator } from './UploadProgressIndicator';

/**
 * The footer's send/stop-button area, factored out of `UserInput.tsx` for
 * the same §3.5 complexity-budget reason as `UserInputEditableArea.tsx`.
 * §3.5 props budget: 9 (grouped).
 */
export interface UserInputFooterProps {
  readonly footer: ReactNode;
  readonly showStop: boolean;
  /**
   * A17: the send control is no longer the "else" of `showStop`. A host with a
   * message queue shows BOTH while a turn is open — Stop ends the run, Send
   * queues the next message (`UserInputSendButtonConfig.keepWhileStreaming`).
   * Without a queue this is `!showStop`, which is the baseline's own either/or.
   * The desktop shows one of them at a time (`resolveFooterControls`).
   */
  readonly showSend: boolean;
  readonly sendControl: UserInputSlots['sendControl'];
  readonly sendControlProps: UserInputSendControlSlotProps;
  readonly showLoading: boolean;
  readonly uploadProgress: number | undefined;
  readonly onStop: (() => void) | undefined;
  readonly stopButtonConfig: UserInputSlotProps['stopButton'];
  readonly styles: UserInputStyles;
}

/** The desktop draws Stop as its one round end button, a square in place of the arrow (a literal MODE test: the web keeps its own). */
const NATIVE = import.meta.env.MODE === 'desktop';

/**
 * Stop. `shortcut`: the host is the chat, whose page also stops on Esc Esc
 * (`useDoubleEscape`), and the tooltip says so; the label stays the name.
 */
function resolveStopLabels(isStopping: boolean, shortcut: boolean, tooltipTitle: string | undefined): { readonly label: string; readonly tooltip: string } {
  if (isStopping) {
    const label = t('chatInput.userInput.stoppingGenerating', 'Stopping...');
    return { label, tooltip: label };
  }
  const label = tooltipTitle ?? t('chatInput.userInput.stopGenerating', 'Stop generating');
  return { label, tooltip: shortcut ? t('chatInput.userInput.stopShortcut', 'Stop · Esc Esc') : label };
}

function StopButton({
  onStop,
  config,
  styles,
  shortcut,
}: {
  readonly onStop: (() => void) | undefined;
  readonly config: UserInputFooterProps['stopButtonConfig'];
  readonly styles: UserInputStyles;
  readonly shortcut: boolean;
}): ReactNode {
  const isStopping = Boolean(config?.isStopping);
  const { label, tooltip } = resolveStopLabels(isStopping, shortcut, config?.tooltipTitle);
  if (NATIVE) {
    return (
      <ComposerSendButton
        label={label}
        tooltip={tooltip}
        disabled={isStopping}
        onClick={() => {
          if (!isStopping) onStop?.();
        }}
        icon={<StopIcon style={stopIconStyle} />}
      />
    );
  }
  return (
    <Tooltip
      title={tooltip}
      placement="top"
    >
      <Box component="span">
        <BaseBtn
          variant={isStopping ? 'secondary' : 'icon'}
          color="secondary"
          sx={isStopping ? (theme: Theme) => ({ display: 'inline-flex', alignItems: 'center', gap: 0.5, px: 1, color: theme.vars.palette.role.textMuted }) : styles.stopButton(config?.iconColor)}
          onClick={isStopping ? undefined : onStop}
          disabled={isStopping}
          aria-label={label}
        >
          <StopIcon style={stopIconStyle} />
          {isStopping && (
            <Typography variant="labelSmall" component="span" sx={{ color: 'inherit' }}>
              {label}
            </Typography>
          )}
        </BaseBtn>
      </Box>
    </Tooltip>
  );
}

export function UserInputFooter(props: UserInputFooterProps): ReactNode {
  const { footer, showStop, showSend, sendControl, sendControlProps, showLoading, uploadProgress, onStop, stopButtonConfig, styles } = props;

  return (
    <Box sx={styles.footer}>
      {footer}
      {showStop && (
        <StopButton
          onStop={onStop}
          config={stopButtonConfig}
          styles={styles}
          shortcut={sendControlProps.config?.keepWhileStreaming === true}
        />
      )}
      {showSend && (
        <Box sx={styles.sendButtonContainer}>
          {sendControl?.(sendControlProps)}
          {showLoading && <UploadProgressIndicator progress={uploadProgress} />}
        </Box>
      )}
    </Box>
  );
}
