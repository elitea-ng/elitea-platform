/**
 * Create or edit one chat template: a name, "Set as default", and its participants (issue 4237).
 *
 * The participants are kept as ids with the name the read gave, for the chips; the server stores ids only. Saving is
 * a full replace (`updateChatTemplate`) or a create; a refusal (limit, name taken, a participant gone, a lost race)
 * is said in the person's words and the dialog stays open.
 */
import { useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import FormControlLabel from '@mui/material/FormControlLabel';

import { wireId } from '@elitea/client-core/ids';

import type { ChatTemplate, ChatTemplateParticipant } from '@/entities/chat-template';
import { useChatTemplateMutations } from '@/entities/chat-template';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';
import { InputBase } from '@/shared/ui/InputBase';

import { templateRefusalText } from '../model/templateRefusal';
import type { TemplateCandidate } from '../model/useTemplateCandidates';
import { TemplateParticipantPicker } from './TemplateParticipantPicker';

/** The server's bounds on one template (the contract's `ChatTemplateWrite`). */
const MAX_NAME = 128;
const MAX_PARTICIPANTS = 20;

export interface ChatTemplateDialogProps {
  readonly projectId: string;
  /** The template being edited; absent for a new one. */
  readonly template: ChatTemplate | undefined;
  readonly onClose: () => void;
}

const sameParticipant = (a: { kind: string; id: number }, b: { kind: string; id: number }): boolean => a.kind === b.kind && a.id === b.id;

export function ChatTemplateDialog({ projectId, template, onClose }: ChatTemplateDialogProps) {
  const [name, setName] = useState(template?.name ?? '');
  const [isDefault, setIsDefault] = useState(template?.is_default ?? false);
  const [participants, setParticipants] = useState<readonly ChatTemplateParticipant[]>(template?.participants ?? []);
  const { create, update } = useChatTemplateMutations(projectId);
  const saving = create.isPending || update.isPending;
  const failure = create.error ?? update.error;

  const toggle = (candidate: TemplateCandidate): void => {
    setParticipants((held) =>
      held.some((entry) => sameParticipant(entry, candidate))
        ? held.filter((entry) => !sameParticipant(entry, candidate))
        : [...held, { kind: candidate.kind, id: candidate.id, project_id: wireId(projectId), name: candidate.name }],
    );
  };
  const save = (): void => {
    const body = {
      name: name.trim(),
      is_default: isDefault,
      participants: participants.map(({ kind, id, project_id }) => ({ kind, id, project_id })),
    };
    const options = { onSuccess: onClose };
    if (template === undefined) create.mutate(body, options);
    else update.mutate({ id: template.id, body }, options);
  };

  return (
    <BaseModal
      open
      onClose={onClose}
      onConfirm={save}
      data-testid="chat-template-dialog"
      title={template === undefined ? t('chatTemplates.dialog.create', 'New chat template') : t('chatTemplates.dialog.edit', 'Edit chat template')}
      actions={{
        confirmText: t('chatTemplates.dialog.save', 'Save'),
        confirming: saving,
        confirmDisabled: name.trim() === '',
      }}
      content={
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2, minWidth: 0 }}>
          <InputBase
            label={t('chatTemplates.dialog.name', 'Name')}
            value={name}
            onChange={(event) => setName(event.target.value)}
            slotProps={{ htmlInput: { maxLength: MAX_NAME, 'data-testid': 'chat-template-name' } }}
          />
          <FormControlLabel
            control={<BaseSwitch checked={isDefault} onChange={(event) => setIsDefault(event.target.checked)} data-testid="chat-template-default" />}
            label={t('chatTemplates.dialog.default', 'Start every new chat with this template')}
          />
          <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1 }} data-testid="chat-template-chosen">
            {participants.map((entry) => (
              <Chip key={`${entry.kind}-${String(entry.id)}`} label={entry.name} onDelete={() => toggle({ kind: entry.kind, id: entry.id, name: entry.name })} />
            ))}
          </Box>
          <TemplateParticipantPicker
            projectId={projectId}
            isChosen={(candidate) => participants.some((entry) => sameParticipant(entry, candidate))}
            onToggle={toggle}
            full={participants.length >= MAX_PARTICIPANTS}
          />
          {failure ? <Alert severity="error" data-testid="chat-template-error">{templateRefusalText(failure)}</Alert> : null}
        </Box>
      }
    />
  );
}
