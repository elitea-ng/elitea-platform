/**
 * Build with AI and Edit with AI for pipelines (ADR-0037 amendment 1): the
 * button for a new pipeline and for a saved, editable one, and the dialog it
 * opens. The dialog reviews a draft and applies it to the editor's unsaved
 * buffer; it never saves.
 */
export { PipelineAiDraftButton } from './ui/PipelineAiDraftButton';
export type { PipelineAiDraftButtonProps } from './ui/PipelineAiDraftButton';
