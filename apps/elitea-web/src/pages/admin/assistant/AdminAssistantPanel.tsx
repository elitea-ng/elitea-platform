/**
 * The console assistant's panel (ADR-0064 section 4, issue 3831): a side panel
 * on a wide window, the whole window on a narrow one. It opens a panel on the
 * server when it appears and closes it when it goes (`useAssistantPanel`).
 *
 * The assistant reads the console as the person and prepares plans; it never
 * applies one. What it writes is drawn by `AnswerView`, which shows no image
 * and no link to another address (`./answerContainment`).
 *
 * Focus moves into the panel when it opens (to the question field, or to the
 * heading while it opens), Esc closes it, and the launcher takes the focus back.
 */
import { useEffect, useRef, useState, type KeyboardEvent, type ReactNode } from 'react';

import { useRouter } from '@tanstack/react-router';

import CloseIcon from '@mui/icons-material/Close';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import IconButton from '@mui/material/IconButton';
import LinearProgress from '@mui/material/LinearProgress';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import useMediaQuery from '@mui/material/useMediaQuery';
import type { Theme } from '@mui/material/styles';

import { CONSOLE_BASE_PATH } from '@/shared/config/consoleBase';
import { t } from '@/shared/i18n';

import { AssistantTranscript } from './AssistantTranscript';
import { refusalSentence } from './assistantMessages';
import { useAssistantPanel, type PanelNavigator } from './useAssistantPanel';

interface AdminAssistantPanelProps {
  readonly onClose: () => void;
  /** A test seam for the sign-in; the console passes none. */
  readonly navigator?: PanelNavigator | undefined;
}

const WIDTH = 420;

function Composer({
  disabled,
  onSend,
}: {
  readonly disabled: boolean;
  readonly onSend: (question: string) => void;
}): ReactNode {
  const [text, setText] = useState('');
  const submit = () => {
    if (text.trim() === '') return;
    onSend(text);
    setText('');
  };
  return (
    <Box sx={{ display: 'flex', gap: 1, alignItems: 'flex-end' }}>
      <TextField
        multiline
        maxRows={5}
        fullWidth
        size="small"
        value={text}
        disabled={disabled}
        label={t('pages.admin.assistant.input', 'Your question')}
        onChange={(event) => setText(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === 'Enter' && !event.shiftKey && !event.nativeEvent.isComposing) {
            event.preventDefault();
            submit();
          }
        }}
        slotProps={{ htmlInput: { maxLength: 4000, 'data-testid': 'assistant-input' } }}
      />
      <Button
        variant="elitea"
        color="primary"
        disabled={disabled || text.trim() === ''}
        onClick={submit}
        data-testid="assistant-send"
      >
        {t('pages.admin.assistant.send', 'Send')}
      </Button>
    </Box>
  );
}

export function AdminAssistantPanel({ onClose, navigator }: AdminAssistantPanelProps): ReactNode {
  const router = useRouter();
  const wide = useMediaQuery((theme: Theme) => theme.breakpoints.up('md'), { noSsr: true });
  const panel = useAssistantPanel(navigator);
  const heading = useRef<HTMLHeadingElement>(null);
  const input = useRef<HTMLDivElement>(null);

  // Into the panel when it appears; to the question field once it is open.
  useEffect(() => {
    if (panel.phase === 'open') input.current?.querySelector('textarea')?.focus();
    else heading.current?.focus();
  }, [panel.phase]);

  const go = (to: string) => {
    const inside = to.startsWith(`${CONSOLE_BASE_PATH}/`) ? to.slice(CONSOLE_BASE_PATH.length) : to;
    void router.navigate({ to: inside as never });
    if (!wide) onClose();
  };
  const review = (planId: string) => go(`${CONSOLE_BASE_PATH}/plans/${encodeURIComponent(planId)}`);
  const onKeyDown = (event: KeyboardEvent) => {
    if (event.key === 'Escape') {
      event.stopPropagation();
      onClose();
    }
  };
  const ended = panel.phase === 'ended';
  const refusal = panel.refusal ?? panel.sendRefusal;
  return (
    <Box
      component="aside"
      aria-label={t('pages.admin.assistant.title', 'Console assistant')}
      onKeyDown={onKeyDown}
      data-testid="assistant-panel"
      sx={{
        display: 'flex',
        flexDirection: 'column',
        backgroundColor: (theme) => theme.vars.palette.background.default,
        borderInlineStart: (theme) => `1px solid ${theme.vars.palette.divider}`,
        ...(wide
          ? { width: WIDTH, flexShrink: 0, height: '100%' }
          : { position: 'fixed', inset: 0, zIndex: (theme) => theme.zIndex.modal }),
      }}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, padding: 2 }}>
        <Typography ref={heading} tabIndex={-1} variant="headingSmall" component="h2" sx={{ flex: 1, outline: 'none' }}>
          {t('pages.admin.assistant.title', 'Console assistant')}
        </Typography>
        <IconButton
          aria-label={t('pages.admin.assistant.close', 'Close the console assistant')}
          onClick={onClose}
          data-testid="assistant-close"
        >
          <CloseIcon />
        </IconButton>
      </Box>
      <Box
        sx={{ flex: 1, minHeight: 0, overflowY: 'auto', padding: 2, display: 'flex', flexDirection: 'column', gap: 2 }}
      >
        {panel.phase === 'opening' ? (
          <LinearProgress aria-label={t('pages.admin.assistant.opening', 'Opening the console assistant...')} />
        ) : null}
        {panel.phase === 'open' ? (
          <Typography variant="bodySmall" color="role.text" component="p">
            {t(
              'pages.admin.assistant.intro',
              'Ask about the console or what to change. The console assistant reads as you and prepares plans. It never applies one: you review and apply a plan on its own page.',
            )}{' '}
            {panel.personalData === 'shown'
              ? t(
                  'pages.admin.assistant.personalShown',
                  'It may read personal data such as names and e-mail addresses.',
                )
              : t('pages.admin.assistant.personalHidden', 'It does not see personal data.')}
          </Typography>
        ) : null}
        <AssistantTranscript turn={panel.turn} onNavigate={go} onReviewPlan={review} />
        {refusal === null || ended ? null : (
          <Alert severity="error" data-testid="assistant-refusal">
            {refusalSentence(refusal)}
          </Alert>
        )}
        {ended ? (
          <Alert
            severity="info"
            data-testid="assistant-ended"
            action={
              <Button color="inherit" size="small" onClick={panel.reopen} data-testid="assistant-reopen">
                {t('pages.admin.assistant.reopen', 'Open again')}
              </Button>
            }
          >
            {t(
              'pages.admin.assistant.ended',
              'The panel ended after 15 minutes. Plans you made stay open on their pages.',
            )}
          </Alert>
        ) : null}
      </Box>
      {panel.phase === 'open' ? (
        <Box ref={input} sx={{ padding: 2 }}>
          <Composer disabled={panel.turn.running} onSend={panel.send} />
        </Box>
      ) : null}
    </Box>
  );
}

export default AdminAssistantPanel;
