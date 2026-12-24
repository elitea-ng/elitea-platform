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
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import type { EvalCaseSource } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import { BaseModal } from '@/shared/ui/BaseModal';
import { BaseTab } from '@/shared/ui/BaseTab';
import { BaseTabs } from '@/shared/ui/BaseTabs';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';

import type { CaseSourceKind } from '../api/evaluationAuthoringApi';
import { evaluationErrorSentence } from '../lib/evaluationError';
import { useCaseSourceMutations, useCaseSources } from '../model/useEvalAuthoring';
import { ChatTurnList } from './ChatTurnList';
import type { AgentId } from '@elitea/client-core/ids';

const columnSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2 };

export interface ChatTurnsDialogProps {
  readonly projectId: string | undefined;
  readonly applicationId: AgentId;
  readonly datasetId: string;
  readonly onClose: () => void;
}

/** A copy of a private chat needs this confirmation; the server refuses the copy without it. */
function needsConfirmation(turn: EvalCaseSource | undefined, confirmedId: string | undefined): boolean {
  return turn?.is_private === true && turn.message_id !== confirmedId;
}

/** Mounted only while it is open, so each opening starts clean. */
export function ChatTurnsDialog({ projectId, applicationId, datasetId, onClose }: ChatTurnsDialogProps): ReactNode {
  const [kind, setKind] = useState<CaseSourceKind>('chats');
  const [query, setQuery] = useState('');
  const [offset, setOffset] = useState(0);
  const [selectedId, setSelectedId] = useState<string>();
  // The confirmation is for ONE turn: another selection asks again.
  const [confirmedId, setConfirmedId] = useState<string>();
  const turnsQuery = useCaseSources(projectId, applicationId, { kind, query: query.trim(), offset });
  const { addFromTurn } = useCaseSourceMutations(projectId, datasetId);

  const turns = turnsQuery.data?.rows ?? [];
  // A turn that left the list with a tab, search or page change is not saved.
  const selected = turnsQuery.isPlaceholderData ? undefined : turns.find((turn) => turn.message_id === selectedId);

  const handleAdd = (): void => {
    if (selected === undefined) return;
    addFromTurn.mutate(
      { message_id: selected.message_id, ...(selected.is_private ? { confirm_private_copy: true } : {}) },
      // Read again after a refusal: the chat can have become private or gone.
      { onSuccess: onClose, onError: () => void turnsQuery.refetch() },
    );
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
        confirmDisabled: selected === undefined || needsConfirmation(selected, confirmedId),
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
            <ChatTurnList
              page={turnsQuery.data}
              isError={turnsQuery.isError}
              isStale={turnsQuery.isPlaceholderData}
              offset={offset}
              selectedId={selected?.message_id}
              onSelect={setSelectedId}
              onOffsetChange={setOffset}
            />
          )}
          {selected?.is_private === true && (
            <FormControlLabel
              control={
                <BaseCheckbox
                  checked={!needsConfirmation(selected, confirmedId)}
                  onChange={(event) => setConfirmedId(event.target.checked ? selected.message_id : undefined)}
                />
              }
              label={t(
                'features.agentEvaluation.turns.confirmPrivate',
                'This chat is private. Copy it for everyone who can read the datasets of this project.',
              )}
            />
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
