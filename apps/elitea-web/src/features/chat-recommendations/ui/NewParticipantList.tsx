import { useCallback } from 'react';
import type { Ref } from 'react';

import { Box, ClickAwayListener, Skeleton, Typography } from '@mui/material';
import { useTheme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { pickListProps } from '@/shared/lib/hooks/useListKeyboardPick';

import NewParticipantCard from './NewParticipantCard';

/**
 * Phase-4 NewParticipantList
 * Stub — no external dependencies. Full implementation wired in Phase 5.
 */
export type NewParticipantListProps = {
  onSelectParticipant: (participant: unknown) => void;
  isLoading?: boolean;
  isFetching?: boolean;
  participants?: unknown[];
  existingParticipantUids?: string[];
  onClose?: () => void;
  title?: string;
  /** The row that Enter picks. Set it (0 or more) and the cards become a listbox; leave it out for a plain set of cards. */
  activeIndex?: number;
  /** The scrolling container. */
  listRef?: Ref<HTMLDivElement>;
};

/** Pulled out of the component body to keep NewParticipantList's own cyclomatic complexity in budget. */
function shouldShowEmptyState(isLoading: boolean, isFetching: boolean, participants: unknown[]): boolean {
  return !isLoading && !participants?.length && !isFetching;
}

const NewParticipantList = ({
  onSelectParticipant,
  isLoading = false,
  isFetching = false,
  participants = [],
  existingParticipantUids = [],
  onClose = () => {},
  title = 'Frequently used',
  activeIndex = -1,
  listRef,
}: NewParticipantListProps) => {
  const theme = useTheme();
  const isListbox = activeIndex >= 0;

  const onClickParticipant = useCallback(
    (participant: unknown) => {
      onSelectParticipant(participant);
    },
    [onSelectParticipant],
  );

  return (
    <ClickAwayListener onClickAway={onClose}>
      <Box
        ref={listRef}
        sx={{
          border: '1px solid',
          borderColor: 'border.lines',
          width: '100%',
          maxHeight: '247px',
          borderRadius: theme.vars.shape.radiusLg,
          boxSizing: 'border-box',
          padding: theme.spacing(1.5),
          display: 'flex',
          flexDirection: 'column',
          gap: theme.spacing(1.5),
          background: theme.vars.palette.background.secondary,
          height: 'auto',
          overflowY: 'auto',
        }}
      >
        <Box
          sx={{
            height: '16px',
            display: 'flex',
            alignItems: 'center',
            width: '100%',
            padding: theme.spacing(0, 1),
          }}
        >
          <Typography variant="subtitle" color="text.primary">
            {title}
          </Typography>
        </Box>
        <Box
          {...(isListbox ? pickListProps(title) : {})}
          sx={{
            display: 'flex',
            flexDirection: 'row',
            flexWrap: 'wrap',
            gap: theme.spacing(1.5),
            width: '100%',
          }}
        >
          {shouldShowEmptyState(isLoading, isFetching, participants) && (
            <Typography variant="bodyMedium" color="text.secondary" sx={{ padding: theme.spacing(0, 1), width: '100%' }}>
              {t('chatRecommendations.newParticipantList.noMatchingResults', 'No matching results')}
            </Typography>
          )}
          {isLoading &&
            Array(6)
              .fill(null)
              .map((_, i) => (
                <Skeleton
                  key={`isLoading-${i}`}
                  variant="rectangular"
                  width={250}
                  height={56}
                  sx={{ borderRadius: theme.vars.shape.radiusMd, border: '1px solid', borderColor: 'border.lines' }}
                />
              ))}
          {!isLoading &&
            (participants as (Record<string, unknown> & { participantId?: string })[]).map((rawItem, idx) => {
              const item = rawItem as { id: string; name: string; description?: string; participantType?: string; project_id?: string };
              const participantType = item.participantType ?? '';
              const projectId = item.project_id ?? '';
              const participantId = `${participantType}_${item.id}_${projectId}`;
              return (
                <NewParticipantCard
                  key={`${participantType}_${item.id}`}
                  participant={item}
                  onClick={onClickParticipant}
                  alreadyExists={existingParticipantUids.includes(participantId)}
                  isActive={idx === activeIndex}
                  isOption={isListbox}
                />
              );
            })}
        </Box>
      </Box>
    </ClickAwayListener>
  );
};

NewParticipantList.displayName = 'NewParticipantList';

export default NewParticipantList;
