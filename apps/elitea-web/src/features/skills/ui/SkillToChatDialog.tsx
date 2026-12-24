/**
 * "Use in a chat" and "Add to a conversation" (ADR-0051 amendment 1, A1.4): pin one skill to a conversation the person
 * picks, or to a new chat.
 *
 * Both are a conversation pin (ADR-0050 amendment 1), so the skill reaches whichever model or agent answers. They
 * differ in what is pinned. "Use in a chat" pins as is: a project skill by id, a Marketplace listing version by
 * reference, nothing forked. "Add to a conversation" forks a listing version into the project first and pins the
 * project's copy. The caller says which by the `resolvePin` it passes, so this dialog only picks the conversation and
 * says why a pin was refused (the five-skill bound, a skill the caller cannot read).
 */
import type { ReactNode } from 'react';
import { useEffect, useMemo, useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import MenuItem from '@mui/material/MenuItem';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { useNavigate } from '@tanstack/react-router';
import { useQueryClient } from '@tanstack/react-query';

import { CONVERSATION_SKILL_LIMIT, conversationSkillKeys } from '@/entities/conversation-skill';
import { listConversationSkills, pinConversationSkill, useListConversations } from '@/shared/api/generated/chat/chat';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import type { PinConversationSkillRequest } from '@/shared/api/generated/model';
import { findLocalThreadPin } from '@/shared/desktop/localThreadPin';
import { unwrapList, unwrapListPage } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';
import { chatRoute } from '@/shared/lib/chatAddress';

import { publishErrorMessage } from '../api/skillPublishApi';
import { wireId, type SkillId } from '@elitea/client-core/ids';

/** The value of the "new chat" choice; a conversation's own value is its id. */
const NEW_CHAT = 'new';

export interface SkillToChatDialogProps {
  readonly open: boolean;
  readonly projectId: string | undefined;
  readonly skillName: string;
  readonly title: string;
  readonly confirmText: string;
  /** What to pin; "Add to a conversation" forks here first. Rejects with the reason when it cannot. */
  readonly resolvePin: () => Promise<PinConversationSkillRequest>;
  /**
   * A local thread on this computer keeps its pins in the desktop host, which takes a project skill only: for a pin
   * that is a Marketplace listing, this forks the version into the project first (the fork-only Add) and gives the copy's
   * id. Omitted where the pin is always a project skill.
   */
  readonly forkForLocal?: (() => Promise<SkillId>) | undefined;
  /** Offers "New chat" and starts it with the resolved pin; omitted where the action is for an existing conversation only. */
  readonly onNewChat?: ((pin: PinConversationSkillRequest) => void) | undefined;
  readonly onClose: () => void;
}

interface ConversationRow {
  readonly id?: string | number;
  readonly uuid?: string;
  readonly name?: string;
}

/** Why a pin was refused, in the person's words. */
function pinRefusalText(error: unknown): string {
  // The desktop host's own refusals for a local thread (IPC.md "Thread history").
  const code = typeof error === 'object' && error !== null ? (error as { code?: unknown }).code : undefined;
  if (code === 'thread_skills_full') return t('skills.toChat.limit', 'A conversation holds at most five skills. Remove one to add another.');
  if (code === 'skill_too_large') return t('skills.toChat.tooLarge', 'The skills pinned to that conversation would be over 64 KiB together, more than a turn can apply. Remove one to add another.');
  if (code === 'skill_unknown') return t('skills.toChat.unavailable', 'That skill is not available to you.');
  const status = error instanceof EliteaApiError && error.failure.kind === 'http' ? error.failure.status : undefined;
  if (status === 409) return t('skills.toChat.limit', 'A conversation holds at most five skills. Remove one to add another.');
  if (status === 404) return t('skills.toChat.unavailable', 'That skill is not available to you.');
  if (status === 403) return t('skills.toChat.forbidden', 'You cannot change the skills of that conversation.');
  return publishErrorMessage(error, t('skills.toChat.failed', 'The skill could not be added. Try again.'));
}

/** The caller's own conversations, newest first as the server lists them, with a name to read. */
function useConversationChoices(projectId: string | undefined, open: boolean): readonly { readonly id: string; readonly uuid?: string | undefined; readonly name: string }[] {
  const query = useListConversations(projectId ?? '', { mine: true, limit: 100, offset: 0 }, { query: { enabled: open && projectId !== undefined } });
  return useMemo(
    () =>
      unwrapList<ConversationRow>(query.data, 'skills.toChat.conversations').flatMap((row) =>
        row.id === undefined ? [] : [{ id: String(row.id), uuid: row.uuid, name: row.name === undefined || row.name === '' ? t('skills.toChat.untitled', 'Untitled chat') : row.name }],
      ),
    [query.data],
  );
}

/**
 * Checks the conversation before the pin is resolved: "Add to a conversation" forks a listing into the project, and a
 * pin the target then refuses would leave that copy behind, one more on every retry (#2294). A conversation this
 * computer ran as a local thread keeps its pins in the host, which refuses its own full list; the fork there is the
 * host's to reuse, so only a conversation the server holds is read.
 */
async function checkTarget(projectId: string, choice: string): Promise<void> {
  if (choice === NEW_CHAT) return;
  if ((await findLocalThreadPin(choice, wireId(projectId))) !== null) return;
  // A list that cannot be read leaves the answer to the pin itself, which says why it was refused.
  const pins = await listConversationSkills(projectId, choice).then(
    (page) => unwrapListPage(page, 'conversationSkills').rows,
    () => [],
  );
  if (pins.length >= CONVERSATION_SKILL_LIMIT) throw Object.assign(new Error('The conversation holds the most skills.'), { code: 'thread_skills_full' });
}

export function SkillToChatDialog({
  open,
  projectId,
  skillName,
  title,
  confirmText,
  resolvePin,
  forkForLocal,
  onNewChat,
  onClose,
}: SkillToChatDialogProps): ReactNode {
  const offersNew = onNewChat !== undefined;
  const [choice, setChoice] = useState('');
  const [message, setMessage] = useState<string>();
  const [busy, setBusy] = useState(false);
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const conversations = useConversationChoices(projectId, open);

  // The dialog stays mounted and toggles `open`: a reopened one must not show the last attempt's pick or error.
  useEffect(() => {
    setChoice(offersNew ? NEW_CHAT : '');
    setMessage(undefined);
    setBusy(false);
  }, [open, skillName, offersNew]);

  const confirm = (): void => {
    if (choice === '' || projectId === undefined) return;
    setMessage(undefined);
    setBusy(true);
    void checkTarget(projectId, choice)
      .then(resolvePin)
      .then(async (pin) => {
        if (choice === NEW_CHAT) {
          onNewChat?.(pin);
          onClose();
          return;
        }
        const local = await findLocalThreadPin(choice, wireId(projectId));
        if (local === null) {
          await pinConversationSkill(projectId, choice, pin);
        } else {
          const skillId = pin.skill_id ?? (await forkForLocal?.());
          if (skillId === undefined) throw new Error('A local thread pins a skill of this project.');
          await local(skillId);
        }
        await queryClient.invalidateQueries({ queryKey: conversationSkillKeys.all(projectId) });
        onClose();
        await navigate(chatRoute(projectId, conversations.find((row) => row.id === choice) ?? choice));
      })
      .catch((error: unknown) => setMessage(pinRefusalText(error)))
      .finally(() => setBusy(false));
  };

  return (
    <BaseModal
      open={open}
      onClose={onClose}
      onConfirm={confirm}
      title={title}
      data-testid="skill-to-chat-dialog"
      actions={{ confirmText, confirming: busy || choice === '' }}
      content={
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2, minWidth: 420 }}>
          <Typography variant="bodySmall">
            {t('skills.toChat.explain', 'Pin “{{name}}” to a conversation. It applies to every message there, whichever model or agent answers.', { name: skillName })}
          </Typography>
          <TextField
            select
            size="small"
            label={t('skills.toChat.conversation', 'Conversation')}
            value={choice}
            onChange={(event) => setChoice(event.target.value)}
            slotProps={{ htmlInput: { 'aria-label': t('skills.toChat.conversation', 'Conversation'), 'data-testid': 'skill-to-chat-choice' } }}
          >
            {offersNew && <MenuItem value={NEW_CHAT}>{t('skills.toChat.newChat', 'New chat')}</MenuItem>}
            {conversations.map((conversation) => (
              <MenuItem key={conversation.id} value={conversation.id}>
                {conversation.name}
              </MenuItem>
            ))}
          </TextField>
          {busy && <LinearProgress />}
          {message !== undefined && (
            <Alert severity="error" data-testid="skill-to-chat-error">
              {message}
            </Alert>
          )}
        </Box>
      }
    />
  );
}
