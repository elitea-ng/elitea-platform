// @ts-nocheck
/**
 * AddNewUserModal — modal for adding users to a conversation.
 *
 * Ported from `[fsd]/features/chat/ui/chat-modal/AddNewUserModal.jsx`.
 *
 * Cross-cutting: uses `entities/participant`'s `useParticipants` and
 * `useFilteredEntityItems` for candidate browsing (issue #33, item 8).
 */
import { memo, useCallback, useMemo, useState } from 'react';

import {
  Box,
  Button,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  TextField,
  Typography,
} from '@mui/material';
import CheckCircleRounded from '@mui/icons-material/CheckCircleRounded';

import { useRouteContext } from '@tanstack/react-router';

import type { Participant } from '@/entities/participant';
import { useParticipants } from '@/entities/participant';
import type { SocialAuthorProfile } from '@/shared/api/generated/model';
import { useGetCurrentAuthor } from '@/shared/api/generated/social/social';

import { t } from '@/shared/i18n';
import { usePublicProjectId } from '@/shared/lib/hooks/usePublicProjectId';
import { personName } from '@/shared/lib/personName';

import { InvitedOutsideListRows } from './InvitedOutsideListRows';
import { WholeTeamOption } from './WholeTeamOption';

/**
 * "Currently selected project id" — local duplicate of `features/chat-input/
 * api/useSelectedProjectId.ts` (and every other Wave-2 feature slice's own
 * copy), NOT an import of it: `no-sideways-features` forbids one
 * `features/*` slice importing another, and no `shared`/`entities`
 * primitive for "the selected project id" exists yet.
 *
 * `@/shared/config` (this file's previous import source) only exports
 * `getConfig`/`Config`/`MissingEnvPage` — it has never exported a
 * `useSelectedProjectId` hook, so that import silently failed to resolve at
 * module load (a real, pre-existing defect independent of the confirmed C5
 * findings this unit fixes).
 */
function useSelectedProjectId(): string | undefined {
  const context: unknown = useRouteContext({ strict: false });
  if (typeof context !== 'object' || context === null) return undefined;
  const auth = (context as { readonly auth?: { readonly getSelectedProjectId?: () => string | undefined } }).auth;
  return auth?.getSelectedProjectId?.();
}

// ---------------------------------------------------------------------------
// Props
// ---------------------------------------------------------------------------

/** Not exported: the barrel re-exports the component only, and no other slice names this shape. */
interface AddNewUserModalProps {
  open: boolean;
  onClose: () => void;
  onAddUsers: (users: Record<string, unknown>[]) => void;
  /**
   * The conversation's CURRENT participants — already-added users are
   * excluded from the candidate list (baseline: `AddNewUserModal.jsx:
   * 14-32`'s `excludedUserIds`, built from `participants.filter(item =>
   * item.entity_name === ChatParticipantType.Users)`).
   *
   * Accepts EITHER shape, and reads both below. The domain rows this slice
   * normalises are camelCase (`entityName`/`entityMeta`); the conversation
   * payload the chat page holds is the raw snake_case wire row
   * (`entity_name`/`entity_meta`). A filter that knew only the first is the
   * exact mismatch that made the rail drop every user row before it was
   * fixed — here it would have re-offered a person who is already in the
   * conversation, and the second add would then 500 or duplicate.
   */
  participants?: readonly (Participant | Readonly<Record<string, unknown>>)[];
  /**
   * The current participant type filter (applications, pipelines, etc.).
   * Defaults to `['user']` — this modal's own baseline
   * (`AddNewUserModal.jsx`) is user-specific by construction (its
   * `DialogTitle` says "Add Participants" but it only ever lists users), and
   * `useParticipants`'s own doc comment documents an *omitted* `types` as
   * "applications + pipelines only, never users" — the opposite of this
   * component's evident purpose.
   */
  types?: string[];
  /** The project filter. */
  projectFilter?: 'all' | 'public' | 'teamProject';
  /**
   * People already invited, shown checked when the picker opens (issue 3910). They can be unchecked, so the
   * confirmation answers the WHOLE invited set, and it is enabled even when everybody was unchecked.
   */
  initialSelected?: readonly Record<string, unknown>[];
}

/** The confirmation: "Save" when the picker opened on people already invited, since it then answers the whole set. */
function ConfirmButton({ editsInvited, count, onClick }: { readonly editsInvited: boolean; readonly count: number; readonly onClick: () => void }): React.ReactElement {
  return (
    <Button onClick={onClick} disabled={count === 0 && !editsInvited} variant="contained" data-testid="add-participants-confirm">
      {editsInvited ? t('chat-participants.modal.save', 'Save') : t('chat-participants.modal.addSelected', 'Add Selected')}
    </Button>
  );
}

const NOBODY: readonly Record<string, unknown>[] = [];

/** "No participants found", unless the picker opened on invited people: those rows are shown even off the list. */
function showsNoResults(isLoading: boolean, visible: number, editsInvited: boolean): boolean {
  return !isLoading && visible === 0 && !editsInvited;
}

/**
 * Current-user identity, resolved the same way every other Wave-2 unit's own
 * duplicated equivalent does per `entities/participant`'s own doc comment
 * (`no-upward-from-entities` forces every caller to resolve this itself) —
 * `useGetCurrentAuthor()` (`shared/api/generated/social/social.ts`), matching
 * `features/chat-conversation-list/ui/folders/FolderItem.tsx`'s own
 * `useCurrentUserId` and `pages/chat/useChatPageData.ts`'s own
 * `currentAuthorOf`. The cast mirrors both of those call sites' own
 * established precedent (`eliteaFetch` throws on a non-2xx response rather
 * than resolving with the error variant, so the declared `N401Response`
 * union arm is unreachable here).
 */
function useCurrentAuthorProfile(): SocialAuthorProfile | undefined {
  const query = useGetCurrentAuthor();
  return query.data?.data as SocialAuthorProfile | undefined;
}

/**
 * AddNewUserModal component — modal for browsing and adding users/toolkits/etc.
 * to a conversation.
 */
const AddNewUserModal = memo((props: AddNewUserModalProps): React.ReactElement => {
  const { open, onClose, onAddUsers, participants, types = ['user'], projectFilter, initialSelected = NOBODY } = props;
  const editsInvited = initialSelected.length > 0;

  const projectId = useSelectedProjectId();
  const currentAuthor = useCurrentAuthorProfile();
  const publicProjectId = usePublicProjectId();
  const [searchQuery, setSearchQuery] = useState('');
  const [selectedUsers, setSelectedUsers] = useState<Record<string, unknown>[]>(() => [...initialSelected]);

  // Use the entity hook for candidate aggregation
  const { participants: candidates, people, isLoading } = useParticipants({
    projectId,
    publicProjectId,
    privateProjectId: currentAuthor?.personal_project_id,
    currentUserId: currentAuthor?.id,
    canListPublicAgents: true,
    query: searchQuery,
    types: types as unknown as Parameters<typeof useParticipants>[0]['types'],
    projectFilter,
    enabled: open,
  });

  // Already-added users are excluded from the candidate list — baseline:
  // `AddNewUserModal.jsx:14-32`'s `excludedUserIds`.
  const excludedUserIds = useMemo(() => {
    const ids = (participants ?? [])
      .filter((item) => (item.entityName ?? item.entity_name) === 'user')
      .map((item) => (item.entityMeta ?? item.entity_meta)?.id)
      .filter((id) => id !== undefined)
      .map((id) => String(id));
    return new Set(ids);
  }, [participants]);

  const visibleCandidates = useMemo(
    () =>
      candidates.filter((candidate) => {
        if (candidate.participantType !== 'user') return true;
        const id = candidate.data?.id;
        if (typeof id !== 'string' && typeof id !== 'number') return true;
        return !excludedUserIds.has(String(id));
      }),
    [candidates, excludedUserIds],
  );

  /** Who "Whole team" does not take: the people already in the chat, and the signed-in person. */
  const leftOut = useMemo(() => new Set([...excludedUserIds, String(currentAuthor?.id)]), [excludedUserIds, currentAuthor?.id]);

  const handleSelectUser = useCallback((user: Record<string, unknown>) => {
    setSelectedUsers((prev) => {
      const exists = prev.some((u) => String(u.id) === String(user.id));
      if (exists) return prev.filter((u) => String(u.id) !== String(user.id));
      return [...prev, user];
    });
  }, []);

  const handleAddSelected = useCallback(() => {
    onAddUsers(selectedUsers);
    setSelectedUsers([]);
    setSearchQuery('');
    onClose();
  }, [selectedUsers, onAddUsers, onClose]);

  // Baseline: `AddNewUserModal.jsx:82-90`'s `handleKeyDown` — Enter submits
  // the current selection immediately, matching the "Add Selected" button.
  const handleKeyDown = useCallback(
    (event: React.KeyboardEvent<HTMLDivElement>) => {
      if (event.key !== 'Enter' || (selectedUsers.length === 0 && !editsInvited)) return;
      event.preventDefault();
      handleAddSelected();
    },
    [selectedUsers, editsInvited, handleAddSelected],
  );

  return (
    <Dialog open={open} onClose={onClose} onKeyDown={handleKeyDown} maxWidth="sm" fullWidth data-testid="add-participants-dialog">
      <DialogTitle>{t('chat-participants.modal.title', 'Add Participants')}</DialogTitle>
      <DialogContent>
        <Box sx={{ mb: 2 }}>
          <TextField
            fullWidth
            placeholder={t('chat-participants.modal.search', 'Search participants...')}
            value={searchQuery}
            onChange={(e) => setSearchQuery(e.target.value)}
            size="small"
            autoComplete="off"
            slotProps={{ htmlInput: { 'data-testid': 'add-participants-search' } }}
          />
        </Box>
        <Box sx={{ maxHeight: 300, overflow: 'auto' }}>
          {isLoading && <Typography variant="bodyMedium" component="p" color="text.disabled">{t('chat-participants.modal.loading', 'Loading...')}</Typography>}
          {showsNoResults(isLoading, visibleCandidates.length, editsInvited) && (
            <Typography variant="bodyMedium" component="p" color="text.disabled">{t('chat-participants.modal.noResults', 'No participants found')}</Typography>
          )}
          <WholeTeamOption candidates={visibleCandidates} searchQuery={searchQuery} selectedUsers={selectedUsers} setSelectedUsers={setSelectedUsers} team={people} leftOut={leftOut} />
          <InvitedOutsideListRows initialSelected={initialSelected} candidates={candidates} selectedUsers={selectedUsers} onToggle={handleSelectUser} active={!isLoading && searchQuery.trim() === ''} />
          {visibleCandidates.map((candidate) => {
            // `candidate` is a `ParticipantEntityItem` (`label`/`data`, not
            // `entity_meta`/`id`) — `candidate.data` is the raw wire row
            // (e.g. `UserRecord`), which is what `onAddUsers` should receive.
            const candidateId = candidate.data?.id;
            const rowKey = typeof candidateId === 'string' || typeof candidateId === 'number' ? String(candidateId) : candidate.label;
            const name = candidate.label || t('chat-participants.common.unknown', 'Unknown');
            const isSelected = selectedUsers.some((u) => String(u.id) === String(candidateId));
            return (
              <Box
                key={rowKey}
                data-testid={`add-participant-option-${rowKey}`}
                onClick={() => handleSelectUser(candidate.data)}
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
                <Typography variant="bodyMedium" component="p">{name}</Typography>
                {isSelected && <CheckCircleRounded sx={{ color: 'primary.main' }} />}
              </Box>
            );
          })}
        </Box>
        {people.hasMore && (
          <Typography variant="bodySmall" component="p" color="text.secondary" sx={{ px: 1, pt: 1 }} data-testid="add-participants-more">
            {t('chat-participants.modal.more', 'There are more people in this project. Search by name or e-mail address to find them.')}
          </Typography>
        )}
        {selectedUsers.length > 0 && (
          <Box sx={{ mt: 2, p: 1, backgroundColor: 'action.selected', borderRadius: 'var(--el-shape-radiusSm, 4px)' }}>
            {/* eslint-disable-next-line i18next/no-literal-string -- placeholder for i18n interpolation */}
            <Typography variant="bodyMedium" component="p" sx={{ mb: 0.5 }}>{`${t('chat-participants.modal.selected', 'Selected ({count}):').replace('{count}', '')} ${selectedUsers.length}`}</Typography>
            {selectedUsers.map((u) => (
              <Typography key={u.id} variant="bodySmall" color="text.secondary">
                • {personName(u) ?? u.entity_meta?.name ?? t('chat-participants.common.unknown', 'Unknown')}
              </Typography>
            ))}
          </Box>
        )}
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose}>{t('chat-participants.modal.cancel', 'Cancel')}</Button>
        <ConfirmButton editsInvited={editsInvited} count={selectedUsers.length} onClick={handleAddSelected} />
      </DialogActions>
    </Dialog>
  );
});

AddNewUserModal.displayName = 'AddNewUserModal';

export default AddNewUserModal;
