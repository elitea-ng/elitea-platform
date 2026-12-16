/**
 * "Whole team: N teammates" — the first row of the Add Participants picker (issue 3909).
 *
 * The teammates are the project's members as the picker lists them right now (the member list is one unpaged read),
 * minus the signed-in person and the people already in the chat, both already left out of `candidates`. Choosing the
 * row selects them all once: a snapshot. People who join the project later are not added.
 */
import { useCallback, useMemo, type Dispatch, type ReactElement, type SetStateAction } from 'react';

import { Box, Typography } from '@mui/material';
import CheckCircleRounded from '@mui/icons-material/CheckCircleRounded';

import type { ParticipantEntityItem } from '@/entities/participant';
import { t } from '@/shared/i18n';

type PickedUser = Record<string, unknown>;

function candidateUserId(candidate: ParticipantEntityItem): string | undefined {
  if (candidate.participantType !== 'user') return undefined;
  const id = (candidate.data as PickedUser | undefined)?.['id'];
  return typeof id === 'string' || typeof id === 'number' ? String(id) : undefined;
}

export function WholeTeamOption(props: {
  readonly candidates: readonly ParticipantEntityItem[];
  /** The row is offered on the unfiltered list only: a search narrows the list, not the team. */
  readonly searchQuery: string;
  readonly selectedUsers: readonly PickedUser[];
  readonly setSelectedUsers: Dispatch<SetStateAction<PickedUser[]>>;
}): ReactElement | null {
  const { candidates, searchQuery, selectedUsers, setSelectedUsers } = props;
  const teammates = useMemo(
    () => (searchQuery.trim() === '' ? candidates.filter((candidate) => candidateUserId(candidate) !== undefined) : []),
    [candidates, searchQuery],
  );
  const chosen = useMemo(() => new Set(selectedUsers.map((user) => String(user['id']))), [selectedUsers]);
  const isSelected = teammates.length > 0 && teammates.every((candidate) => chosen.has(candidateUserId(candidate) ?? ''));

  const onToggle = useCallback(() => {
    const ids = new Set(teammates.map(candidateUserId));
    setSelectedUsers((prev) => {
      if (isSelected) return prev.filter((user) => !ids.has(String(user['id'])));
      const already = new Set(prev.map((user) => String(user['id'])));
      return [...prev, ...teammates.filter((candidate) => !already.has(candidateUserId(candidate) ?? '')).map((candidate) => candidate.data as PickedUser)];
    });
  }, [teammates, isSelected, setSelectedUsers]);

  if (teammates.length === 0) return null;
  return (
    <Box
      data-testid="add-participant-whole-team"
      onClick={onToggle}
      sx={{
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'space-between',
        p: 1,
        borderRadius: 'var(--el-shape-radiusSm, 4px)',
        cursor: 'pointer',
        backgroundColor: isSelected ? 'action.selected' : 'transparent',
        '&:hover': { backgroundColor: 'action.hover' },
      }}
    >
      <Typography variant="labelMedium" component="p">{t('chat-participants.modal.wholeTeam', 'Whole team: {{count}} teammates', { count: teammates.length })}</Typography>
      {isSelected && <CheckCircleRounded sx={{ color: 'role.primary' }} />}
    </Box>
  );
}
