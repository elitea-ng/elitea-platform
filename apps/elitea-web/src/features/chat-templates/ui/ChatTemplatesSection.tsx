/**
 * Settings › General › "Chat templates" (issue 4237): up to five named sets of participants; the default one is what
 * a new chat starts with. Any member reads them; the project admin (`models.project_settings.edit`, passed as
 * `canEdit`) writes them, and the server enforces it.
 */
import { memo, useState } from 'react';

import DeleteOutlineIcon from '@mui/icons-material/DeleteOutlined';
import EditOutlinedIcon from '@mui/icons-material/EditOutlined';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import IconButton from '@mui/material/IconButton';
import LinearProgress from '@mui/material/LinearProgress';
import Typography from '@mui/material/Typography';

import type { ChatTemplate } from '@/entities/chat-template';
import { CHAT_TEMPLATE_LIMIT, useChatTemplateMutations, useChatTemplates } from '@/entities/chat-template';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { ChatTemplateDialog } from './ChatTemplateDialog';

export interface ChatTemplatesSectionProps {
  readonly projectId: string;
  readonly canEdit: boolean;
}

interface DialogState {
  readonly open: boolean;
  readonly template: ChatTemplate | undefined;
}

function TemplateRow({ template, canEdit, onEdit, onDelete }: {
  readonly template: ChatTemplate;
  readonly canEdit: boolean;
  readonly onEdit: () => void;
  readonly onDelete: () => void;
}) {
  const names = template.participants.map((entry) => entry.name).join(', ');
  return (
    <Box component="li" sx={{ display: 'flex', alignItems: 'center', gap: 1, py: 1 }} data-testid="chat-template-row">
      <Box sx={{ flex: 1, minWidth: 0 }}>
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
          <Typography variant="labelMedium" sx={{ color: 'role.text' }}>{template.name}</Typography>
          {template.is_default ? <Chip size="small" label={t('chatTemplates.default', 'Default')} data-testid="chat-template-default-chip" /> : null}
        </Box>
        <Typography variant="bodySmall" sx={{ color: 'role.text' }}>
          {names === '' ? t('chatTemplates.noParticipants', 'No participants') : names}
        </Typography>
      </Box>
      {canEdit ? (
        <>
          <IconButton aria-label={t('chatTemplates.edit', 'Edit template')} onClick={onEdit} size="small" data-testid="chat-template-edit"><EditOutlinedIcon fontSize="small" /></IconButton>
          <IconButton aria-label={t('chatTemplates.delete', 'Delete template')} onClick={onDelete} size="small" data-testid="chat-template-delete"><DeleteOutlineIcon fontSize="small" /></IconButton>
        </>
      ) : null}
    </Box>
  );
}

export const ChatTemplatesSection = memo(function ChatTemplatesSection({ projectId, canEdit }: ChatTemplatesSectionProps) {
  const templates = useChatTemplates(projectId);
  const { remove } = useChatTemplateMutations(projectId);
  const [dialog, setDialog] = useState<DialogState>({ open: false, template: undefined });
  if (templates.isPending) return <LinearProgress />;
  if (templates.isError) return <Alert severity="error" data-testid="chat-templates-error">{t('chatTemplates.readError', "The project's chat templates could not be read.")}</Alert>;
  const held = templates.data;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }} data-testid="chat-templates">
      <Typography variant="bodySmall" sx={{ color: 'role.text' }}>
        {t('chatTemplates.intro', 'A new chat starts with the default template\'s participants. Anyone who opens a chat may use it; each person only gets what they may use.')}
      </Typography>
      <Typography variant="labelSmall" sx={{ color: 'role.text' }} data-testid="chat-templates-count">
        {t('chatTemplates.count', '{{count}} of {{limit}} templates', { count: held.length, limit: CHAT_TEMPLATE_LIMIT })}
      </Typography>
      {held.length === 0 ? (
        <Typography variant="bodySmall" sx={{ color: 'role.text' }} data-testid="chat-templates-empty">{t('chatTemplates.empty', 'No chat templates yet.')}</Typography>
      ) : (
        <Box component="ul" sx={{ listStyle: 'none', m: 0, p: 0 }}>
          {held.map((template) => (
            <TemplateRow
              key={template.id}
              template={template}
              canEdit={canEdit}
              onEdit={() => setDialog({ open: true, template })}
              onDelete={() => remove.mutate(template.id)}
            />
          ))}
        </Box>
      )}
      {remove.isError ? <Alert severity="error">{t('chatTemplates.deleteError', 'The template could not be deleted. Try again.')}</Alert> : null}
      {canEdit ? (
        <Box>
          <BaseBtn variant="secondary" disabled={held.length >= CHAT_TEMPLATE_LIMIT} onClick={() => setDialog({ open: true, template: undefined })} data-testid="chat-template-add">
            {t('chatTemplates.add', '+ Template')}
          </BaseBtn>
        </Box>
      ) : null}
      {dialog.open ? <ChatTemplateDialog projectId={projectId} template={dialog.template} onClose={() => setDialog({ open: false, template: undefined })} /> : null}
    </Box>
  );
});
