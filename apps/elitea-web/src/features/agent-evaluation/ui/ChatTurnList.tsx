/** One page of the turns a person can copy into a dataset (issue 4139). */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Radio from '@mui/material/Radio';
import RadioGroup from '@mui/material/RadioGroup';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { EvalCaseSource, EvalCaseSourceList } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { CASE_SOURCE_PAGE_SIZE } from '../api/evaluationAuthoringApi';
import { EvaluationStatus } from './EvaluationStatus';
import { secondaryTextSx } from './secondaryText';

const turnSx: SxProps<Theme> = { alignItems: 'flex-start', marginBottom: 1 };
const turnTextSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', minWidth: 0, paddingTop: 1 };
const clampSx = {
  display: '-webkit-box',
  WebkitBoxOrient: 'vertical' as const,
  WebkitLineClamp: 3,
  overflow: 'hidden',
  overflowWrap: 'anywhere',
};
const secondaryClampSx: SxProps<Theme> = (theme: Theme) => ({ ...clampSx, color: theme.vars.palette.role.text });
const pagerSx: SxProps<Theme> = { display: 'flex', gap: 1 };

function TurnLabel({ turn }: { readonly turn: EvalCaseSource }): ReactNode {
  const name = turn.conversation_name === '' ? t('features.agentEvaluation.turns.unnamed', 'Unnamed chat') : turn.conversation_name;
  return (
    <Box component="span" sx={turnTextSx}>
      <Typography component="span" variant="bodyMedium" sx={clampSx}>
        {turn.input}
      </Typography>
      <Typography component="span" variant="bodySmall" sx={secondaryClampSx}>
        {t('features.agentEvaluation.cases.expected', 'Expected: {{answer}}', { answer: turn.expected_output })}
      </Typography>
      <Typography component="span" variant="bodySmall" sx={secondaryTextSx}>
        {[
          name,
          new Date(turn.created_at).toLocaleString(),
          ...(turn.is_private ? [t('features.agentEvaluation.turns.private', 'Private chat')] : []),
        ].join(' · ')}
      </Typography>
    </Box>
  );
}

export interface ChatTurnListProps {
  readonly page: EvalCaseSourceList | undefined;
  readonly isError: boolean;
  /** The rows are from the previous query while the next one loads. */
  readonly isStale: boolean;
  readonly offset: number;
  readonly selectedId: string | undefined;
  readonly onSelect: (messageId: string) => void;
  readonly onOffsetChange: (offset: number) => void;
}

export function ChatTurnList(props: ChatTurnListProps): ReactNode {
  const { page, isError, isStale, offset, selectedId, onSelect, onOffsetChange } = props;
  const turns = page?.rows ?? [];
  const hasMore = page?.has_more === true;
  return (
    <>
      <EvaluationStatus
        isError={isError}
        isEmpty={turns.length === 0}
        errorText={t('features.agentEvaluation.turns.loadFailed', 'Failed to load the chats of this agent.')}
        emptyText={t('features.agentEvaluation.turns.empty', 'No finished answers of this agent that you can open.')}
      />
      <RadioGroup
        value={selectedId ?? ''}
        onChange={(event) => onSelect(event.target.value)}
        aria-label={t('features.agentEvaluation.turns.select', 'Select one answer')}
      >
        {turns.map((turn) => (
          <FormControlLabel
            key={turn.message_id}
            value={turn.message_id}
            control={<Radio />}
            label={<TurnLabel turn={turn} />}
            sx={turnSx}
          />
        ))}
      </RadioGroup>
      {(offset > 0 || hasMore) && (
        <Box sx={pagerSx}>
          <BaseBtn
            variant="tertiary"
            disabled={offset === 0}
            onClick={() => onOffsetChange(Math.max(0, offset - CASE_SOURCE_PAGE_SIZE))}
          >
            {t('features.agentEvaluation.turns.newer', 'Newer')}
          </BaseBtn>
          <BaseBtn
            variant="tertiary"
            disabled={!hasMore || isStale}
            onClick={() => onOffsetChange(offset + CASE_SOURCE_PAGE_SIZE)}
          >
            {t('features.agentEvaluation.turns.older', 'Older')}
          </BaseBtn>
        </Box>
      )}
    </>
  );
}
