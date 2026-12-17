/**
 * The wiki chat's model choice, composed by the PAGE (issue 3990): the picker
 * is the model-selector widget's, which `widgets/deepwiki` may not import, so
 * the page builds it and hands it down with the chosen model. The same
 * choice as Inventory Ask (`useToolkitModelChoice`), kept apart from it.
 */
import type { ToolkitSettings } from '@/entities/wiki';
import { ToolkitModelPicker, useToolkitModelChoice } from '@/widgets/llm-model-selector';

/** The toolkit's own model: the platform's key, else the legacy prefixed one. */
function toolkitModelOf(settings: ToolkitSettings | undefined): string {
  const model = settings?.['llm_model'] ?? settings?.['toolkit_configuration_llm_model'];
  return typeof model === 'string' ? model : '';
}

export function useWikiChatModel(projectId: string, toolkitId: string, settings: ToolkitSettings | undefined) {
  const choice = useToolkitModelChoice({ scope: 'deepwiki', projectId, toolkitId, toolkitModel: toolkitModelOf(settings) });
  return { llmModel: choice.value, modelPicker: <ToolkitModelPicker choice={choice} /> };
}
