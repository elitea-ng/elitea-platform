/**
 * From chats & runs (issue 4139): add a case from ONE turn a person selects.
 *
 * The server lists only the turns the caller may read, and checks that again
 * when the case is stored. Only the id of the answer is sent.
 *
 * THE COPY NOTICE IS ALWAYS VISIBLE, above the list and not in a tooltip: the
 * case is a copy in a project dataset, and people who cannot open the chat can
 * read it there.
 */
import { useState, type ReactNode, type SyntheticEvent } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import FormControlLabel from '@mui/material/FormControlLabel';
import Radio from '@mui/material/Radio';
import RadioGroup from '@mui/material/RadioGroup';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { EvalCaseSource } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';
import { BaseTab } from '@/shared/ui/BaseTab';
import { BaseTabs } from '@/shared/ui/BaseTabs';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';

import { CASE_SOURCE_PAGE_SIZE, type CaseSourceKind } from '../api/evaluationAuthoringApi';
import { evaluationErrorSentence } from '../lib/evaluationError';
import { useCaseSourceMutations, useCaseSources } from '../model/useEvalAuthoring';
import { EvaluationStatus } from './EvaluationStatus';

const columnSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2 };
const turnSx: SxProps<Theme> = { alignItems: 'flex-start', marginBottom: 1 };
const turnTextSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', minWidth: 0, paddingTop: 1 };
const clampSx: SxProps<Theme> = {
  display: '-webkit-box',
  WebkitBoxOrient: 'vertical',
  WebkitLineClamp: 3,
  overflow: 'hidden',
  overflowWrap: 'anywhere',
};
const pagerSx: SxProps<Theme> = { display: 'flex', gap: 1 };

function TurnLabel({ turn }: { readonly turn: EvalCaseSource }): ReactNode {
  const name = turn.conversation_name === '' ? t('features.agentEvaluation.turns.unnamed', 'Unnamed chat') : turn.conversation_name;
  return (
    <Box component="span" sx={turnTextSx}>
      <Typography component="span" variant="bodyMedium" sx={clampSx}>
        {turn.input}
      </Typography>
      <Typography component="span" variant="bodySmall" color="text.secondary" sx={clampSx}>
        {t('features.agentEvaluation.cases.expected', 'Expected: {{answer}}', { answer: turn.expected_output })}
      </Typography>
      <Typography component="span" variant="bodySmall" color="text.secondary">
        {[
          name,
          new Date(turn.created_at).toLocaleString(),
          ...(turn.is_private ? [t('features.agentEvaluation.turns.private', 'Private chat')] : []),
        ].join(' · ')}
      </Typography>
    </Box>
  );
}

export interface ChatTurnsDialogProps {
  readonly projectId: string | undefined;
  readonly applicationId: number;
  readonly datasetId: string;
  readonly onClose: () => void;
}

/** Mounted only while it is open, so each opening starts clean. */
export function ChatTurnsDialog({ projectId, applicationId, datasetId, onClose }: ChatTurnsDialogProps): ReactNode {
  const [kind, setKind] = useState<CaseSourceKind>('chats');
  const [query, setQuery] = useState('');
  const [offset, setOffset] = useState(0);
  const [selectedId, setSelectedId] = useState<string>();
  const turnsQuery = useCaseSources(projectId, applicationId, { kind, query: query.trim(), offset });
  const { addFromTurn } = useCaseSourceMutations(projectId, datasetId);

  const turns = turnsQuery.data?.rows ?? [];
  // A turn that left the list with a tab, search or page change is not saved.
  const selected = turnsQuery.isPlaceholderData ? undefined : turns.find((turn) => turn.message_id === selectedId);

  const handleAdd = (): void => {
    if (selected !== undefined) addFromTurn.mutate(selected.message_id, { onSuccess: onClose });
  };

  return (
    <BaseModal
      open
      variant="complex"
      data-testid="dataset-turns-dialog"
      title={t('features.agentEvaluation.turns.title', 'Add a case from chats & runs')}
      onClose={onClose}
      onConfirm={handleAdd}
      actions={{
        confirmText: t('features.agentEvaluation.cases.add', 'Add case'),
        confirming: addFromTurn.isPending,
        confirmDisabled: selected === undefined,
      }}
      content={
        <Box sx={columnSx}>
          <Alert severity="warning" data-testid="dataset-turns-notice">
            {t(
              'features.agentEvaluation.turns.notice',
              'Add case copies the question and the answer into this dataset. Everyone in the project who can read its datasets can read the copy, also when the chat is private. The copy stays if the chat is deleted. Attachments are not copied.',
            )}
          </Alert>
          <BaseTabs
            value={kind}
            onChange={(_event: SyntheticEvent, value: CaseSourceKind) => {
              setKind(value);
              setOffset(0);
            }}
            aria-label={t('features.agentEvaluation.turns.kinds', 'Source')}
          >
            <BaseTab value="chats" label={t('features.agentEvaluation.turns.chats', 'Chats')} />
            <BaseTab value="runs" label={t('features.agentEvaluation.turns.runs', 'History runs')} />
          </BaseTabs>
          <SimpleSearchBar
            value={query}
            onChange={(value) => {
              setQuery(value);
              setOffset(0);
            }}
            placeholder={t('features.agentEvaluation.turns.search', 'Search chats and answers')}
            aria-label={t('features.agentEvaluation.turns.search', 'Search chats and answers')}
          />
          {turnsQuery.isPending ? (
            <CircularProgress aria-label={t('features.agentEvaluation.turns.loading', 'Loading chats')} />
          ) : (
            <EvaluationStatus
              isError={turnsQuery.isError}
              isEmpty={turns.length === 0}
              errorText={t('features.agentEvaluation.turns.loadFailed', 'Failed to load the chats of this agent.')}
              emptyText={t('features.agentEvaluation.turns.empty', 'No finished answers of this agent that you can open.')}
            />
          )}
          <RadioGroup
            value={selected?.message_id ?? ''}
            onChange={(event) => setSelectedId(event.target.value)}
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
          {(offset > 0 || turnsQuery.data?.has_more === true) && (
            <Box sx={pagerSx}>
              <BaseBtn
                variant="tertiary"
                disabled={offset === 0}
                onClick={() => setOffset(Math.max(0, offset - CASE_SOURCE_PAGE_SIZE))}
              >
                {t('features.agentEvaluation.turns.newer', 'Newer')}
              </BaseBtn>
              <BaseBtn
                variant="tertiary"
                disabled={turnsQuery.data?.has_more !== true || turnsQuery.isPlaceholderData}
                onClick={() => setOffset(offset + CASE_SOURCE_PAGE_SIZE)}
              >
                {t('features.agentEvaluation.turns.older', 'Older')}
              </BaseBtn>
            </Box>
          )}
          {addFromTurn.isError && (
            <Typography role="alert" variant="bodyMedium" component="p" color="error" data-testid="dataset-turns-error">
              {evaluationErrorSentence(addFromTurn.error)}
            </Typography>
          )}
        </Box>
      }
    />
  );
}
