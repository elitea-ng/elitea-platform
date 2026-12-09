/**
 * One inline card for an authored pipeline pause (`interrupt_before` /
 * `interrupt_after`), in the generic `ChatHitlActions` card's visual
 * language (reference `ChatHitlActions.jsx` `container`/`message`/
 * `buttonContainer` styles). EliteaUI has no screen of its own for this
 * pause, so nothing new is invented: no raw thread ids or proof kinds, no
 * prefilled text box, no multi-select — each pause continues on its own.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { CheckedIcon } from '@/shared/ui/icons/checked-icon';

/** @public Props for `StaticPauseCard`. */
export interface StaticPauseCardProps {
  readonly nodeName: string;
  readonly message?: string | undefined;
  readonly guidance?: string | undefined;
  readonly disabled?: boolean;
  readonly error?: string | undefined;
  readonly onContinue: () => void;
}

const styles = {
  container: (theme: Theme) => ({
    width: '100%',
    boxSizing: 'border-box',
    display: 'flex',
    flexDirection: 'column',
    p: 2,
    gap: 1.5,
    borderRadius: theme.vars.shape.radiusMd,
    backgroundColor: theme.vars.palette.role.elevated,
    border: `1px solid ${theme.vars.palette.role.border}`,
    borderLeft: `3px solid ${theme.vars.palette.role.signal}`,
    boxShadow: theme.vars.palette.boxShadow.aiAnswer,
    alignItems: 'flex-start',
  }),
  message: (theme: Theme) => ({ color: theme.vars.palette.role.text }),
  printerContent: (theme: Theme) => ({
    color: theme.vars.palette.role.text,
    backgroundColor: theme.vars.palette.role.surface,
    border: `1px solid ${theme.vars.palette.role.border}`,
    borderLeft: `2px solid ${theme.vars.palette.role.signal}`,
    borderRadius: theme.vars.shape.radiusSm,
    px: 1.5,
    py: 1,
    boxSizing: 'border-box',
    width: '100%',
    whiteSpace: 'pre-wrap',
    wordBreak: 'break-word',
  }),
  guidance: (theme: Theme) => ({
    color: theme.vars.palette.role.textMuted,
    borderTop: `1px solid ${theme.vars.palette.role.border}`,
    pt: 1,
    width: '100%',
  }),
  error: (theme: Theme) => ({ color: theme.vars.palette.role.danger }),
  header: { display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1, width: '100%' },
  headerTitle: (theme: Theme) => ({ fontWeight: 600, color: theme.vars.palette.role.text }),
  headerBadge: (theme: Theme) => ({
    px: 1,
    py: 0.25,
    borderRadius: theme.vars.shape.radiusSm,
    backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.warning} 14%, transparent)`,
    color: theme.vars.palette.role.warning,
    fontWeight: 500,
    flexShrink: 0,
  }),
  buttons: { display: 'flex', gap: 1, alignItems: 'center', flexWrap: 'wrap', pt: 0.5 },
} as const;

export function StaticPauseCard({ nodeName, message, guidance, disabled = false, error, onContinue }: StaticPauseCardProps): ReactNode {
  const printerMessage =
    typeof message === 'string' && message.trim() !== '' && message !== 'Execution paused. Reply to continue.'
      ? message
      : undefined;
  const guidanceText = typeof guidance === 'string' && guidance.trim() !== '' ? guidance : undefined;
  const trimmedNodeName = typeof nodeName === 'string' ? nodeName.trim() : '';
  return (
    <Box data-testid="chat-static-pause-panel" sx={styles.container}>
      {trimmedNodeName && (
        <Box sx={styles.header}>
          <Typography variant="labelSmall" component="span" sx={styles.headerTitle}>
            {t('features.chatMessages.staticPause.printerHeader', 'Printer: {{name}}', { name: trimmedNodeName })}
          </Typography>
          <Typography variant="labelSmall" component="span" sx={styles.headerBadge}>
            {t('features.chatMessages.staticPause.hitlBadge', 'HITL pause')}
          </Typography>
        </Box>
      )}
      {printerMessage ? (
        <>
          <Typography data-testid="chat-static-pause-content" variant="bodyMedium" component="div" sx={styles.printerContent}>
            {printerMessage}
          </Typography>
          {guidanceText && (
            <Typography data-testid="chat-static-pause-guidance" variant="bodySmall" component="p" sx={styles.guidance}>
              {guidanceText}
            </Typography>
          )}
        </>
      ) : (
        <Typography variant="bodyMedium" component="p" sx={styles.message}>
          {t('features.chatMessages.staticPause.message', 'Execution paused at static interrupt. Choose the action to proceed or type the continuation message in chat.')}
        </Typography>
      )}
      {error && (
        <Typography variant="bodySmall" component="p" role="alert" sx={styles.error}>
          {error}
        </Typography>
      )}
      <Box sx={styles.buttons}>
        <BaseBtn
          data-testid="chat-static-pause-continue-button"
          variant="positive"
          startIcon={<CheckedIcon />}
          onClick={onContinue}
          disabled={disabled}
        >
          {t('features.chatMessages.staticPause.continue', 'Continue')}
        </BaseBtn>
      </Box>
    </Box>
  );
}
