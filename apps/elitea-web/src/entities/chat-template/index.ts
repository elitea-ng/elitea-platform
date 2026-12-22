/** Chat templates (issue 4237): a project's saved starting participants for a new chat. */
export type { ChatTemplate, ChatTemplateParticipant } from '@/shared/api/generated/model';
export { CHAT_TEMPLATE_LIMIT, useChatTemplateMutations, useChatTemplates } from './model/useChatTemplates';
