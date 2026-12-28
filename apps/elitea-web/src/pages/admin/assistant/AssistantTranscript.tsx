/**
 * The conversation of the console assistant's panel. The container is a live
 * region, so a screen reader hears each answer when it arrives; a question of
 * the person is drawn plain.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { AnswerView } from './AnswerView';
import { PlanCard } from './PlanCard';
import type { TurnState } from './assistantTurn';

interface AssistantTranscriptProps {
  readonly turn: TurnState;
  readonly onNavigate: (to: string) => void;
  readonly onReviewPlan: (planId: string) => void;
}

export function AssistantTranscript({ turn, onNavigate, onReviewPlan }: AssistantTranscriptProps): ReactNode {
  return (
    <Box
      role="log"
      aria-live="polite"
      aria-label={t('pages.admin.assistant.log', 'Conversation with the console assistant')}
      sx={{ display: 'flex', flexDirection: 'column', gap: 2 }}
      data-testid="assistant-log"
    >
      {turn.items.map((item) => {
        switch (item.kind) {
          case 'user':
            return (
              <Typography
                key={item.id}
                variant="bodyMedium"
                component="p"
                sx={{ fontWeight: 600, overflowWrap: 'anywhere' }}
              >
                {item.text}
              </Typography>
            );
          case 'answer':
            return <AnswerView key={item.id} text={item.text} onNavigate={onNavigate} />;
          case 'plan':
            return <PlanCard key={item.id} plan={item.plan} onReview={onReviewPlan} />;
          case 'failed':
            return (
              <Alert key={item.id} severity="error">
                {t('pages.admin.assistant.failed', 'The console assistant could not finish this answer. Ask again.')}
              </Alert>
            );
        }
      })}
      {turn.running ? (
        <Typography variant="bodySmall" color="role.text" component="p" data-testid="assistant-working">
          {t('pages.admin.assistant.working', 'The console assistant is working...')}
        </Typography>
      ) : null}
    </Box>
  );
}
