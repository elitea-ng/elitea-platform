/**
 * The `answer` HITL control — the clarifying questions an `ask_user` pause
 * asks, and the one submit that resumes the run with them.
 *
 * There is no baseline for this card: `ask_user` is a capability of the NATIVE
 * runtime (`services/elitea-worker-rust/src/agents/internal_tools.rs`), and
 * the paused row it stores carries `guardrail_type: 'clarifying_question'`
 * with `available_actions: ['answer']` — an action the old approve/reject card
 * matched against no branch, so the pause rendered its question text with ZERO
 * controls under it and the run could never be resumed.
 *
 * Its own file for the §3.5 400-line budget: `ChatHitlActions.tsx` already
 * carries two card branches.
 *
 * WHAT THE SUBMITTED VALUE IS. One JSON object, `{ [question.id]: answer }`,
 * serialised to a string because every layer between here and the continuation
 * body types `value` as one. `AskUserRequest::format_answer` parses it back
 * and refuses an id it never asked about, so the keys are the ids off the
 * questions themselves and never anything derived on screen. A multi-select
 * question answers with an ARRAY; every other question answers with a string.
 *
 * ONE QUESTION AT A TIME (#940 A8, ELITEA-2790/2791/2792). A pause with more
 * than one question is a stepped flow — "Question 2 of 3", Back/Next, Submit
 * only on the last — and a pause with exactly one is unchanged: the question
 * and a Submit, with no progress indicator and no navigation. That split is
 * the cases' own, and it is also why the stepping is not a second component:
 * the single-question card IS this card with one step, so a separate
 * implementation would be a second place for the answer-building rules
 * (`buildAnswerValue`) to drift.
 *
 * NOTHING IS SUBMITTED UNTIL THE LAST STEP. Navigating keeps every answer in
 * this component's own state — Back re-populates what was typed or picked —
 * and the single `onSubmit` carries all of them at once, because the runtime
 * substitutes ONE tool result for the parked call and a per-question resume
 * would need a second pause it never created.
 */
import type { ReactNode } from 'react';
import { useState } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import type { HitlQuestion } from '../../lib/hitlInterrupts';
import {
  buildAnswerValue,
  FALLBACK_QUESTIONS,
  isAnswered,
  isMultiSelect,
  isOptional,
  questionId,
  type SelectionMap,
  type TextMap,
} from './answerQuestionsHelpers';
import { QuestionRow } from './QuestionRow';

/** @public Props for `AnswerQuestionsControl`. */
export interface AnswerQuestionsControlProps {
  /** The pause's clarifying questions, in the order the model asked them. */
  readonly questions: readonly HitlQuestion[];
  /** Whether the controls are disabled (a resume already in flight). */
  readonly disabled?: boolean;
  /** Called with the JSON-encoded `{id: answer}` object. */
  readonly onSubmit: (value: string) => void;
}

/**
 * `AnswerQuestionsControl` — the questions, the answers, and the submit that
 * carries them back to the paused run.
 */
export function AnswerQuestionsControl({
  questions,
  disabled = false,
  onSubmit,
}: AnswerQuestionsControlProps): ReactNode {
  const [selected, setSelected] = useState<SelectionMap>({});
  const [typed, setTyped] = useState<TextMap>({});
  const [step, setStep] = useState(0);

  const pick = (question: HitlQuestion, index: number, label: string): void => {
    const id = questionId(question, index);
    setSelected((previous) => {
      const current = previous[id] ?? [];
      if (!isMultiSelect(question)) {
        // Single-select: a second click on the SAME option clears it, so a
        // mis-click is recoverable without reloading the paused message.
        return { ...previous, [id]: current[0] === label ? [] : [label] };
      }
      return {
        ...previous,
        [id]: current.includes(label) ? current.filter((entry) => entry !== label) : [...current, label],
      };
    });
  };

  const freeTextOnly = questions.length === 0;
  const rows = freeTextOnly ? FALLBACK_QUESTIONS : questions;
  const answers = buildAnswerValue(rows, selected, typed);
  // The bare string for the no-questions fallback, the keyed object otherwise.
  const submitted: string | Record<string, string | readonly string[]> = freeTextOnly
    ? ((answers['q1'] as string | undefined) ?? '')
    : answers;
  // `step` is clamped rather than trusted: a pause whose questions change
  // under an open card (a re-render from a refreshed transcript) must not
  // leave the index past the end and render nothing at all.
  const lastStep = rows.length - 1;
  const current = Math.min(step, lastStep);
  const question = rows[current];
  const onLastStep = current === lastStep;
  const stepped = rows.length > 1;
  // ELITEA-2790/2792: a REQUIRED question blocks Next and Submit until it is
  // answered; an optional one never does. The gate is per-STEP, not over the
  // whole set, because the user can only see the step they are on — a Submit
  // disabled by an unanswered question three screens back is a dead end.
  const canAdvance =
    question === undefined || isOptional(question) || isAnswered(question, current, selected, typed);
  // The last step additionally has to produce SOMETHING: an all-optional flow
  // that submits an empty object resumes the run with no answer at all, which
  // reads to the model as a user who said nothing rather than one who skipped.
  const canSubmit = freeTextOnly
    ? submitted !== ''
    : canAdvance && Object.keys(answers).length > 0;

  return (
    <Box
      sx={(theme: Theme) => ({
        display: 'flex',
        flexDirection: 'column',
        gap: 1.5,
        mt: 1,
        width: '100%',
        boxSizing: 'border-box',
        p: 2,
        borderRadius: theme.vars.shape.radiusMd,
        backgroundColor: theme.vars.palette.role.elevated,
        border: `1px solid ${theme.vars.palette.role.border}`,
        boxShadow: theme.vars.palette.boxShadow.aiAnswer,
      })}
    >
      {stepped && (
        <Typography
          data-testid="hitl-answer-progress"
          variant="labelSmall"
          sx={(theme: Theme) => ({
            alignSelf: 'flex-start',
            px: 1,
            py: 0.5,
            borderRadius: theme.vars.shape.radiusPill,
            backgroundColor: theme.vars.palette.role.surface,
            border: `1px solid ${theme.vars.palette.role.border}`,
            color: theme.vars.palette.role.textMuted,
          })}
        >
          {t('chatMessages.hitlAnswer.progress', 'Question {{current}} of {{total}}', {
            current: current + 1,
            total: rows.length,
          })}
        </Typography>
      )}
      {question !== undefined && (
        <QuestionRow
          key={questionId(question, current)}
          question={question}
          index={current}
          disabled={disabled}
          picked={selected[questionId(question, current)] ?? []}
          text={typed[questionId(question, current)] ?? ''}
          onPick={(label) => pick(question, current, label)}
          onText={(value) => setTyped((previous) => ({ ...previous, [questionId(question, current)]: value }))}
        />
      )}
      <Box sx={{ display: 'flex', gap: 1, alignItems: 'center', justifyContent: 'flex-end', pt: 0.5 }}>
        {stepped && current > 0 && (
          <BaseBtn
            data-testid="hitl-answer-back"
            size="small"
            variant="secondary"
            onClick={() => setStep(current - 1)}
            disabled={disabled}
          >
            {t('chatMessages.hitlAnswer.back', 'Back')}
          </BaseBtn>
        )}
        {!onLastStep && (
          <BaseBtn
            data-testid="hitl-answer-next"
            size="small"
            variant="contained"
            onClick={() => setStep(current + 1)}
            disabled={disabled || !canAdvance}
          >
            {t('chatMessages.hitlAnswer.next', 'Next')}
          </BaseBtn>
        )}
        {onLastStep && (
        <BaseBtn
          data-testid="hitl-answer-submit"
          size="small"
          variant="contained"
          onClick={() => onSubmit(JSON.stringify(submitted))}
          disabled={disabled || !canSubmit}
        >
          {t('chatMessages.hitlAnswer.submit', 'Send answer')}
        </BaseBtn>
        )}
      </Box>
    </Box>
  );
}
