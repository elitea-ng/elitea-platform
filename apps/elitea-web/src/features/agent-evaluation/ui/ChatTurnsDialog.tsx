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
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';
import { BaseTab } from '@/shared/ui/BaseTab';
import { BaseTabs } from '@/shared/ui/BaseTabs';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';

import type { CaseSourceKind } from '../api/evaluationAuthoringApi';
import { evaluationErrorSentence } from '../lib/evaluationError';
import { useCaseSourceMutations, useCaseSources } from '../model/useEvalAuthoring';
import { ChatTurnList } from './ChatTurnList';

const columnSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 2 };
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
