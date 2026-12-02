/**
 * One question row of `AnswerQuestionsControl`: its header, its text, its
 * option buttons and its free-text field.
 *
 * Split out of `AnswerQuestionsControl.tsx` to keep that file under the §3.5
 * 400-line budget — see that file's own header for the feature this supports.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Stack from '@mui/material/Stack';
import type { Theme } from '@mui/material/styles';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseCheckbox, CHECKBOX_MODES } from '@/shared/ui/BaseCheckbox';

import type { HitlQuestion } from '../../lib/hitlInterrupts';
import { isMultiSelect, isOptional, optionLabel } from './answerQuestionsHelpers';

export interface QuestionRowProps {
  readonly question: HitlQuestion;
  readonly index: number;
  readonly disabled: boolean;
  readonly picked: readonly string[];
  readonly text: string;
  readonly onPick: (label: string) => void;
  readonly onText: (value: string) => void;
}

const optionRowSx = (theme: Theme, isPicked: boolean, rowDisabled: boolean) => ({
  display: 'flex',
  alignItems: 'flex-start',
  gap: 1,
  px: 1.5,
  py: 1,
  borderRadius: theme.vars.shape.radiusSm,
  border: `1px solid ${isPicked ? theme.vars.palette.role.primary : theme.vars.palette.role.border}`,
  backgroundColor: isPicked ? theme.vars.palette.role.selected : theme.vars.palette.role.surface,
  cursor: rowDisabled ? 'default' : 'pointer',
  transition: 'background-color 120ms ease, border-color 120ms ease',
  ...(rowDisabled
    ? {}
    : {
        '&:hover': {
          backgroundColor: isPicked ? theme.vars.palette.role.selected : theme.vars.palette.role.hover,
          borderColor: isPicked ? theme.vars.palette.role.primary : theme.vars.palette.role.borderStrong,
        },
      }),
});

const optionButtonSx = (theme: Theme, isPicked: boolean) => ({
  justifyContent: 'flex-start',
  textAlign: 'left',
  minWidth: 0,
  px: isPicked ? 1.5 : 0.5,
  py: 0,
  minHeight: '1.5rem',
  borderRadius: theme.vars.shape.radiusSm,
  textTransform: 'none',
  fontWeight: isPicked ? 600 : 500,
  ...(isPicked
    ? {}
    : {
        color: theme.vars.palette.role.text,
        backgroundColor: 'transparent',
        '&:hover': { backgroundColor: 'transparent' },
      }),
});

const customInputSx = (theme: Theme) => ({
  borderRadius: theme.vars.shape.radiusSm,
  backgroundColor: theme.vars.palette.role.surface,
  '& .MuiOutlinedInput-notchedOutline': {
    borderColor: theme.vars.palette.role.borderStrong,
  },
  '&:hover .MuiOutlinedInput-notchedOutline': {
    borderColor: theme.vars.palette.role.textMuted,
  },
  '&.Mui-focused .MuiOutlinedInput-notchedOutline': {
    borderColor: theme.vars.palette.role.primary,
  },
});

/** One question: its header, its text, its option rows and its free-text field. */
export function QuestionRow({ question, index, disabled, picked, text, onPick, onText }: QuestionRowProps): ReactNode {
  const options = question.options ?? [];
  const multiSelect = isMultiSelect(question);
  // A question with no options cannot be answered any other way, so the field
  // is offered whether or not the model set `allow_other`.
  const showText = question.allow_other === true || options.length === 0;

  return (
    <Box
      data-testid={`hitl-answer-question-${index}`}
      sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}
    >
      {question.header && (
        <Typography
          variant="subtitle"
          sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}
        >
          {question.header}
        </Typography>
      )}
      {question.question && (
        <Typography
          variant="headingSmall"
          component="p"
          sx={(theme: Theme) => ({ color: theme.vars.palette.role.text, margin: 0 })}
        >
          {question.question}
          {/* ELITEA-2792 step 1: an optional question SAYS so. Without it the
              relaxed Next/Submit rule is invisible — the user cannot tell a
              question they may skip from one whose control is enabled because
              they already answered it. */}
          {isOptional(question) && (
            <Typography
              component="span"
              data-testid={`hitl-answer-optional-${index}`}
              variant="bodySmall"
              sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, ml: 0.5 })}
            >
              {t('chatMessages.hitlAnswer.optional', '(optional)')}
            </Typography>
          )}
        </Typography>
      )}
      {options.length > 0 && (
        <Stack
          direction="column"
          spacing={1}
          sx={{ width: '100%' }}
        >
          {options.map((option, optionIndex) => {
            const label = optionLabel(option);
            const isPicked = picked.includes(label);
            const optionDisabled = disabled || !label;
            return (
              <Box
                key={`${label}-${optionIndex}`}
                onClick={() => { if (!optionDisabled) onPick(label); }}
                sx={(theme: Theme) => optionRowSx(theme, isPicked, optionDisabled)}
              >
                <BaseCheckbox
                  mode={multiSelect ? CHECKBOX_MODES.checkbox : CHECKBOX_MODES.radio}
                  size="small"
                  checked={isPicked}
                  readOnly
                  disabled={optionDisabled}
                  tabIndex={-1}
                  aria-hidden
                  sx={{ p: 0, pointerEvents: 'none' }}
                />
                <Box sx={{ display: 'flex', flexDirection: 'column', flex: 1, minWidth: 0, alignItems: 'flex-start', gap: 0.5 }}>
                  <Button
                    data-testid={`hitl-answer-option-${index}-${optionIndex}`}
                    size="small"
                    variant={isPicked ? 'contained' : 'text'}
                    color="primary"
                    onClick={(event) => {
                      event.stopPropagation();
                      onPick(label);
                    }}
                    disabled={optionDisabled}
                    {...(option.description ? { title: option.description } : {})}
                    sx={(theme: Theme) => optionButtonSx(theme, isPicked)}
                  >
                    {label}
                  </Button>
                  {option.description && (
                    <Typography
                      variant="bodySmall"
                      sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, pl: 0.5 })}
                    >
                      {option.description}
                    </Typography>
                  )}
                </Box>
              </Box>
            );
          })}
        </Stack>
      )}
      {showText && (
        <TextField
          fullWidth
          size="small"
          value={text}
          onChange={(event) => onText(event.target.value)}
          disabled={disabled}
          placeholder={t('chatMessages.hitlAnswer.otherPlaceholder', 'Type another answer…')}
          slotProps={{ htmlInput: { 'data-testid': `hitl-answer-other-${index}` } }}
          sx={customInputSx}
        />
      )}
    </Box>
  );
}
