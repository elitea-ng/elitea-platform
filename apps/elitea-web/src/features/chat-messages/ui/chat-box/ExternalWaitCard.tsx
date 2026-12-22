/**
 * The card of a run that waits for something outside the conversation
 * (ADR-0045 Amendment 1, story C3, issue 4122): "Waiting for CI on #123
 * (0123abc) · last checked 14:05 · 3 of 18 checks running", with Stop, Check
 * now and Continue now.
 *
 * Nothing here answers the ledger card: the decision route refuses it (409
 * `interrupt_action_not_allowed`), so a card of this kind, or of a kind this
 * build does not know, shows no generic answer button. A kind with no wait
 * behind it (an unknown one, or one whose wait is not read yet) shows its own
 * message and Stop only.
 */
import type { ReactNode } from 'react';
import { useEffect, useState } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import type { ExternalWait, ExternalWaitCardState } from '../../lib/externalWait';

/** @public Props for `ExternalWaitCard`. */
export interface ExternalWaitCardProps {
  /** The card's own text, shown when no wait is known (an unknown kind, or the list is not read yet). */
  readonly message: string;
  readonly state: ExternalWaitCardState;
  /** Stops the running answer; absent when this view cannot stop it. */
  readonly onStop?: (() => void) | undefined;
  readonly isStopping?: boolean | undefined;
  readonly onCheck?: (() => void) | undefined;
  readonly onContinue?: (() => void) | undefined;
}

const styles = {
  container: (theme: Theme) => ({
    width: '100%',
    boxSizing: 'border-box',
    display: 'flex',
    flexDirection: 'column',
    p: 2,
    gap: 1,
    borderRadius: theme.vars.shape.radiusMd,
    backgroundColor: theme.vars.palette.role.elevated,
    border: `1px solid ${theme.vars.palette.role.border}`,
    borderLeft: `3px solid ${theme.vars.palette.role.signal}`,
    alignItems: 'flex-start',
  }),
  title: (theme: Theme) => ({ color: theme.vars.palette.role.text, fontWeight: 600 }),
  detail: (theme: Theme) => ({ color: theme.vars.palette.role.textMuted }),
  notice: (theme: Theme) => ({ color: theme.vars.palette.role.danger }),
  buttons: { display: 'flex', gap: 1, alignItems: 'center', flexWrap: 'wrap', pt: 0.5 },
} as const;

/** `14:05` in the reader's locale, or `undefined` for a time that does not parse. */
function clockTime(iso: string): string | undefined {
  const date = new Date(iso);
  return Number.isNaN(date.getTime()) ? undefined : date.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' });
}

function headline(wait: ExternalWait | undefined, message: string): string {
  if (!wait) return message;
  const sha = wait.sha === null ? '' : wait.sha.slice(0, 7);
  if (wait.pr_number !== null && sha) return t('features.chatMessages.externalWait.titlePrSha', 'Waiting for CI on #{{pr}} ({{sha}})', { pr: String(wait.pr_number), sha });
  if (wait.pr_number !== null) return t('features.chatMessages.externalWait.titlePr', 'Waiting for CI on #{{pr}}', { pr: String(wait.pr_number) });
  if (wait.ref) return t('features.chatMessages.externalWait.titleRef', 'Waiting for CI on {{ref}}', { ref: wait.ref });
  return t('features.chatMessages.externalWait.title', 'Waiting for CI to finish.');
}

function checksText(checks: ExternalWait['checks']): string | undefined {
  if (checks === null) return undefined;
  if (checks.total === 0) return t('features.chatMessages.externalWait.noChecks', 'no checks yet');
  if (checks.running > 0) {
    return checks.total === 1
      ? t('features.chatMessages.externalWait.runningOne', '{{running}} of 1 check running', { running: String(checks.running) })
      : t('features.chatMessages.externalWait.running', '{{running}} of {{total}} checks running', { running: String(checks.running), total: String(checks.total) });
  }
  return checks.total === 1
    ? t('features.chatMessages.externalWait.finishedOne', '1 check finished')
    : t('features.chatMessages.externalWait.finished', '{{total}} checks finished', { total: String(checks.total) });
}

/** "last checked 14:05 · 3 of 18 checks running"; "not checked yet" before the first poll. */
function detailText(wait: ExternalWait | undefined): string | undefined {
  if (!wait) return undefined;
  const at = wait.last_checked_at === null ? undefined : clockTime(wait.last_checked_at);
  const checked = at === undefined
    ? t('features.chatMessages.externalWait.notChecked', 'not checked yet')
    : t('features.chatMessages.externalWait.lastChecked', 'last checked {{time}}', { time: at });
  return [checked, checksText(wait.checks)].filter(Boolean).join(' · ');
}

/** Whole seconds left until `retryAt`, ticking each second; 0 once it has passed or when there is none. */
function useSecondsUntil(retryAt: number | undefined): number {
  const [clock, setClock] = useState(() => ({ retryAt, now: Date.now() }));
  // A new `retryAt` is read against the current time in the same render: with the time of the card's last tick (or of
  // its mount) the first frame would show more seconds than the server asked for.
  if (clock.retryAt !== retryAt) setClock({ retryAt, now: Date.now() });
  useEffect(() => {
    if (retryAt === undefined) return undefined;
    const timer = setInterval(() => {
      setClock({ retryAt, now: Date.now() });
      if (Date.now() >= retryAt) clearInterval(timer);
    }, 1000);
    return () => clearInterval(timer);
  }, [retryAt]);
  return retryAt === undefined ? 0 : Math.max(0, Math.ceil((retryAt - clock.now) / 1000));
}

function noticeText(reason: ExternalWaitCardState['notice']): string | undefined {
  switch (reason) {
    case 'forbidden':
      return t('features.chatMessages.externalWait.forbidden', 'You are not allowed to do that for this run.');
    case 'unavailable':
    case 'invalid':
      return t('features.chatMessages.externalWait.unavailable', 'Could not reach the server. Try again.');
    case 'not_found':
    case undefined:
      return undefined;
  }
}

export function ExternalWaitCard({ message, state, onStop, isStopping = false, onCheck, onContinue }: ExternalWaitCardProps): ReactNode {
  const { wait, busy, notice, continued } = state;
  const secondsLeft = useSecondsUntil(state.retryAt);
  const detail = continued ? t('features.chatMessages.externalWait.continuing', 'Continuing…') : detailText(wait);
  const noticeLine = secondsLeft > 0
    ? t('features.chatMessages.externalWait.tooSoon', 'You can check again in {{count}} s', { count: secondsLeft })
    : noticeText(notice);
  const idle = busy === undefined && !continued;
  return (
    <Box data-testid="chat-external-wait-card" sx={styles.container}>
      <Typography variant="bodyMedium" component="p" aria-live="polite" sx={styles.title}>{headline(wait, message)}</Typography>
      {detail && <Typography data-testid="chat-external-wait-detail" variant="bodySmall" component="p" sx={styles.detail}>{detail}</Typography>}
      {noticeLine && <Typography data-testid="chat-external-wait-notice" variant="bodySmall" component="p" role="alert" sx={styles.notice}>{noticeLine}</Typography>}
      <Box sx={styles.buttons}>
        {onStop && (
          <BaseBtn data-testid="chat-external-wait-stop" variant="secondary" disabled={isStopping || continued} onClick={onStop}>
            {t('features.chatMessages.externalWait.stop', 'Stop')}
          </BaseBtn>
        )}
        {wait && (
          <>
            <BaseBtn data-testid="chat-external-wait-check" variant="secondary" disabled={!idle || !wait.can_check || secondsLeft > 0} onClick={onCheck}>
              {t('features.chatMessages.externalWait.check', 'Check now')}
            </BaseBtn>
            <BaseBtn data-testid="chat-external-wait-continue" variant="positive" disabled={!idle || !wait.can_continue} onClick={onContinue}>
              {t('features.chatMessages.externalWait.continue', 'Continue now')}
            </BaseBtn>
          </>
        )}
      </Box>
    </Box>
  );
}
