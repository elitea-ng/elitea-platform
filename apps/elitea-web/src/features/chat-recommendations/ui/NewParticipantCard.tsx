import { memo, useCallback } from 'react';
import type { ReactNode } from 'react';

import { Box, Tooltip, Typography } from '@mui/material';

import { t } from '@/shared/i18n';
import { pickRowProps } from '@/shared/lib/hooks/useListKeyboardPick';
import { usePublicProjectId } from '@/shared/lib/hooks/usePublicProjectId';

import { EntityIcon } from './EntityIcon';

/**
 * Mirrors `features/chat-participants/model/constants.ts`'s
 * `ChatParticipantType.Applications`/`.Pipelines` values — this feature
 * cannot import that module (`no-sideways-features`), so the wire literals
 * are inlined here instead.
 */
const APPLICATIONS_TYPE = 'applications';
const PIPELINES_TYPE = 'pipelines';

export type NewParticipantCardProps = {
  participant: {
    id: string;
    name: string;
    description?: string;
    participantType?: string;
    project_id?: string;
    agent_type?: string;
    type?: string;
    icon_meta?: { component?: ReactNode; url?: string };
  };
  onClick: (participant: NewParticipantCardProps['participant']) => void;
  alreadyExists?: boolean;
  isActive?: boolean;
  /** The card is a row of a keyboard list (`role="option"`), where `isActive` marks the row Enter picks. */
  isOption?: boolean;
};

/** Ported from `NewParticipantCard.jsx:90-97`. */
function deriveTypeLabel(participant: NewParticipantCardProps['participant']): string {
  if (participant.participantType === APPLICATIONS_TYPE) {
    return participant.agent_type === 'pipeline' ? t('chatRecommendations.card.pipeline', 'pipeline') : t('chatRecommendations.card.agent', 'agent');
  }
  if (participant.type?.toLowerCase().endsWith('mcp')) {
    return t('chatRecommendations.card.mcp', 'MCP');
  }
  return participant.participantType ?? t('chatRecommendations.card.agent', 'agent');
}

/** Ported from `NewParticipantCard.jsx:99-101`. */
function isPublicBadgeVisible(participant: NewParticipantCardProps['participant'], publicProjectId: string): boolean {
  return (
    publicProjectId !== '' &&
    participant.project_id === publicProjectId &&
    (participant.participantType === APPLICATIONS_TYPE || participant.participantType === PIPELINES_TYPE)
  );
}

/** `entityType` EntityIcon needs — 'user' has no distinct wire `participantType` value from the toolkit/user catalog fallback other than `'user'` itself. */
function deriveEntityIconType(participant: NewParticipantCardProps['participant']): 'agent' | 'pipeline' | 'toolkit' | 'user' {
  if (participant.participantType === 'user') return 'user';
  if (participant.participantType === 'toolkit') return 'toolkit';
  if (participant.agent_type === 'pipeline' || participant.participantType === PIPELINES_TYPE) return 'pipeline';
  return 'agent';
}

const NewParticipantCard = memo(({ participant, onClick, alreadyExists = false, isActive = false, isOption = false }: NewParticipantCardProps) => {
  const publicProjectId = usePublicProjectId();
  const onClickHandler = useCallback(
    (e: React.MouseEvent) => {
      e.stopPropagation();
      onClick(participant);
    },
    [onClick, participant],
  );

  return (
    <Tooltip
      enterDelay={1000}
      enterNextDelay={1000}
      placement="top"
      title={
        <>
          <Typography variant="labelSmall" sx={{ fontWeight: 700 }}>{participant.name}</Typography>
          <Typography variant="bodySmall">{participant.description ?? ''}</Typography>
        </>
      }
    >
      <Box
        {...(isOption ? pickRowProps(isActive) : {})}
        onClick={onClickHandler}
        sx={(theme) => ({
          display: 'flex',
          alignItems: 'center',
          gap: '0.75rem',
          borderRadius: theme.vars.shape.radiusMd,
          padding: '0.5rem 0.75rem',
          height: '3.5rem',
          cursor: alreadyExists ? 'default' : 'pointer',
          // The active row looks as in the "#" list of the chat's own agents (`UserMentionList`, issue 3931). An outline
          // takes no room, so the cards do not move as the highlight does.
          backgroundColor: isActive ? theme.vars.palette.role.selected : 'transparent',
          outline: isActive ? `0.0625rem solid ${theme.vars.palette.role.primary}` : 'none',
          outlineOffset: '-0.0625rem',
          border: alreadyExists ? '1px solid' : 'none',
          borderColor: 'border.userMessageEditor',
          '&:hover': {
            backgroundColor: isActive ? theme.vars.palette.role.selected : theme.vars.palette.role.hover,
          },
        })}
      >
        <EntityIcon
          icon={participant.icon_meta}
          entityType={deriveEntityIconType(participant)}
        />
        <Box sx={{ flex: 1, minWidth: 0 }}>
          <Typography
            variant="headingSmall"
            color="text.secondary"
            sx={{
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            }}
          >
            {participant.name}
          </Typography>
          <Typography variant="bodySmall" color="text.default" sx={{ textTransform: 'capitalize' }}>
            {deriveTypeLabel(participant)}
          </Typography>
        </Box>
        {isPublicBadgeVisible(participant, publicProjectId) && (
          <Box
            sx={(theme) => ({
              boxSizing: 'border-box',
              display: 'flex',
              flexDirection: 'row',
              alignItems: 'center',
              padding: '0.125rem 0.375rem',
              height: '1.25rem',
              borderRadius: theme.vars.shape.radiusPill,
              border: '1px solid',
              borderColor: 'border.lines',
            })}
          >
            <Typography variant="bodySmall" sx={{ textTransform: 'none', color: 'text.metrics' }}>
              {t('chatRecommendations.card.public', 'Public')}
            </Typography>
          </Box>
        )}
      </Box>
    </Tooltip>
  );
});

NewParticipantCard.displayName = 'NewParticipantCard';

export default NewParticipantCard;
