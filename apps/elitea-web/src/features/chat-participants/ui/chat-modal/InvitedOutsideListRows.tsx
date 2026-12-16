/**
 * People already invited whom the member list does not hold (issue 3910): someone who has since left the project, or a
 * list that leaves them out. They are still part of what the picker answers, so they are shown, checked, and can be
 * unchecked like any other row, instead of being sent back without the person seeing them.
 */
import type { ReactElement } from 'react';

import { Box, Typography } from '@mui/material';
import CheckCircleRounded from '@mui/icons-material/CheckCircleRounded';

import type { ParticipantEntityItem } from '@/entities/participant';
import { t } from '@/shared/i18n';

type PickedUser = Record<string, unknown>;

function nameOf(user: Readonly<PickedUser>): string {
  const name = user['name'];
  return typeof name === 'string' && name !== '' ? name : t('chat-participants.common.unknown', 'Unknown');
}

export function InvitedOutsideListRows(props: {
  readonly initialSelected: readonly PickedUser[];
  readonly candidates: readonly ParticipantEntityItem[];
  readonly selectedUsers: readonly PickedUser[];
  readonly onToggle: (user: PickedUser) => void;
  /** Shown on the settled, unfiltered list only: while loading or searching, absence from the list means nothing. */
  readonly active: boolean;
}): ReactElement | null {
  const { initialSelected, candidates, selectedUsers, onToggle, active } = props;
  if (!active) return null;
  const listed = new Set(candidates.map((candidate) => String(candidate.data['id'])));
  const outside = initialSelected.filter((user) => !listed.has(String(user['id'])));
  if (outside.length === 0) return null;
  return (
    <>
      {outside.map((user) => {
        const id = String(user['id']);
        const isSelected = selectedUsers.some((chosen) => String(chosen['id']) === id);
        return (
          <Box
            key={id}
            data-testid={`add-participant-option-${id}`}
            onClick={() => onToggle(user)}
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
            <Typography variant="bodyMedium" component="p">{nameOf(user)}</Typography>
            {isSelected && <CheckCircleRounded sx={{ color: 'role.primary' }} />}
          </Box>
        );
      })}
    </>
  );
}
