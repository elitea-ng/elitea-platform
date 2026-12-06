/**
 * The guardrail and blocked notices under one answer (ADR-0043 decision 1,
 * issue 2012; ADR-0058 decision 10, E6.3).
 *
 * A refused turn shows one blocked notice per refusal (`BlockedNotice`): the
 * failure frame's notice at once, replaced by the notices route's answer,
 * which adds the support reference, when the turn settles. A redaction or a
 * warning keeps its own sentence. When a blocked notice explains why the turn
 * failed, the generic error (`children`) is left out, because it would only
 * repeat the problem less clearly.
 */
import type { ReactNode } from 'react';

import type { BlockedNotice as Notice } from '@elitea/client-core/stream';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';

import { BlockedNotice } from '@/shared/ui/BlockedNotice';

import { answerBlockedNotices, isRefusalNotice, noticesExplainFailure } from '../../lib/answerBlockedNotices';
import { guardrailNoticeSeverity, guardrailNoticeText } from '../../lib/guardrailNoticeText';
import type { ChatMessage } from '../../lib/convertMessagesToChatHistory.types';
import { useGuardrailNotices } from '../../model/useGuardrailNotices';

export interface AnswerGuardrailsProps {
  readonly answer: Pick<ChatMessage, 'executionId' | 'taskId' | 'exception' | 'failureCode' | 'blockedNotice'>;
  readonly projectId: string | undefined;
  /** The turn has ended: nothing is streaming or loading. */
  readonly settled: boolean;
  /** The generic error of a failed answer; shown unless a notice explains the failure. */
  readonly children?: ReactNode;
}

function noticeKey(notice: Notice, index: number): string {
  return `${notice.kind}:${notice.stage ?? ''}:${notice.reference ?? String(index)}`;
}

export function AnswerGuardrails({ answer, projectId, settled, children }: AnswerGuardrailsProps): ReactNode {
  const failed = !!answer.exception;
  const found = useGuardrailNotices({
    projectId, runId: answer.executionId ?? answer.taskId, settled, failed,
    failureCode: answer.failureCode, framed: answer.blockedNotice !== undefined, live: answer.executionId !== undefined,
  });
  const frame = failed ? answer.blockedNotice : undefined;
  const blocked = answerBlockedNotices(frame, { blocked: found.blockedNotices, old: found.notices });
  const others = found.notices.filter((notice) => !isRefusalNotice(notice));
  const explained = failed && noticesExplainFailure(frame, blocked, answer.failureCode);
  return (
    <>
      {blocked.length + others.length > 0 && (
        <Box data-testid="guardrail-notices" sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, mt: 1, mb: 0.5 }}>
          {blocked.map((notice, index) => <BlockedNotice key={noticeKey(notice, index)} notice={notice} />)}
          {others.map((notice) => (
            <Alert
              key={`${notice.stage}:${notice.guardrail}:${notice.detector}:${notice.kind}`}
              severity={guardrailNoticeSeverity(notice.kind)}
              variant="outlined"
              data-testid={`guardrail-notice-${notice.kind}`}
            >
              {guardrailNoticeText(notice)}
            </Alert>
          ))}
        </Box>
      )}
      {explained ? null : children}
    </>
  );
}
