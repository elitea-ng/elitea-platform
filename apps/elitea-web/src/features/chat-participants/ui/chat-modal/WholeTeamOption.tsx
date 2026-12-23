/**
 * "Whole team (N)" — the first row of the Add Participants picker (issue 3909).
 *
 * The teammates are the project's members, minus the signed-in person and the people already in the chat (`leftOut`).
 * Choosing the row selects them all once: a snapshot. People who join the project later are not added.
 *
 * The picker lists one page of members. In a larger project the row reads all of them when it is chosen (issue 4456),
 * so it states no number before that; the "Selected" line below the list then states it.
 */
import { useCallback, useMemo, useState, type Dispatch, type ReactElement, type SetStateAction } from 'react';

import { Box, Typography } from '@mui/material';
import CheckCircleRounded from '@mui/icons-material/CheckCircleRounded';

import type { ParticipantEntityItem, UseParticipantsResult } from '@/entities/participant';
import { t } from '@/shared/i18n';

type PickedUser = Record<string, unknown>;

function candidateUserId(candidate: ParticipantEntityItem): string | undefined {
  if (candidate.participantType !== 'user') return undefined;
  const id = (candidate.data as PickedUser | undefined)?.['id'];
  return typeof id === 'string' || typeof id === 'number' ? String(id) : undefined;
}

function wholeTeamLabel(count: number | undefined, state: 'idle' | 'reading' | 'failed'): string {
  if (state === 'reading') return t('chat-participants.modal.wholeTeamReading', 'Whole team: reading the list…');
  if (state === 'failed') return t('chat-participants.modal.wholeTeamFailed', 'Whole team: the list could not be read. Select to try again.');
  return count === undefined ? t('chat-participants.modal.wholeTeamAll', 'Whole team') : t('chat-participants.modal.wholeTeam', 'Whole team ({{count}})', { count });
}

export function WholeTeamOption(props: {
  readonly candidates: readonly ParticipantEntityItem[];
  /** The row is offered on the unfiltered list only: a search narrows the list, not the team. */
  readonly searchQuery: string;
  readonly selectedUsers: readonly PickedUser[];
  readonly setSelectedUsers: Dispatch<SetStateAction<PickedUser[]>>;
  readonly team: UseParticipantsResult['people'];
  readonly leftOut: ReadonlySet<string>;
}): ReactElement | null {
  const { candidates, searchQuery, selectedUsers, setSelectedUsers, team, leftOut } = props;
  const listed = useMemo(
    () => (searchQuery.trim() === '' ? candidates.filter((candidate) => candidateUserId(candidate) !== undefined).map((candidate) => candidate.data as PickedUser) : []),
    [candidates, searchQuery],
  );
  /** Everybody, once read: `undefined` while the list is only a part of the team. */
  const [everyone, setEveryone] = useState<readonly PickedUser[]>();
  const [state, setState] = useState<'idle' | 'reading' | 'failed'>('idle');
  const teammates = team.hasMore ? everyone : listed;
  const chosen = useMemo(() => new Set(selectedUsers.map((user) => String(user['id']))), [selectedUsers]);
  const isSelected = teammates !== undefined && teammates.length > 0 && teammates.every((user) => chosen.has(String(user['id'])));

  const add = useCallback(
    (users: readonly PickedUser[]) =>
      setSelectedUsers((prev) => {
        const already = new Set(prev.map((user) => String(user['id'])));
        return [...prev, ...users.filter((user) => !already.has(String(user['id'])))];
      }),
    [setSelectedUsers],
  );

  const onToggle = useCallback(() => {
    if (state === 'reading') return;
    if (isSelected) {
      const ids = new Set(teammates.map((user) => String(user['id'])));
      setSelectedUsers((prev) => prev.filter((user) => !ids.has(String(user['id']))));
      return;
    }
    if (teammates !== undefined) {
      add(teammates);
      return;
    }
    setState('reading');
    team.readAll().then(
      (members) => {
        const others = members.filter((member) => !leftOut.has(member.id));
        setEveryone(others);
        add(others);
        setState('idle');
      },
      () => setState('failed'),
    );
  }, [state, isSelected, teammates, setSelectedUsers, add, team, leftOut]);

  if (listed.length === 0) return null;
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
      <Typography variant="labelMedium" component="p">{wholeTeamLabel(teammates?.length, state)}</Typography>
      {isSelected && <CheckCircleRounded sx={{ color: 'role.primary' }} />}
    </Box>
  );
}
