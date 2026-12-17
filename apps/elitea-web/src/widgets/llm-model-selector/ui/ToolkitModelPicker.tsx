/**
 * The model picker a provider toolkit's chat shows (Inventory Ask #3971,
 * DeepWiki chat #3990): the composer's picker over a `useToolkitModelChoice`.
 */
import type { ToolkitModelChoice } from '../model/useToolkitModelChoice';
import { ComposerModelPicker } from './ComposerModelPicker';

export function ToolkitModelPicker({
  choice,
  disabled,
}: {
  readonly choice: ToolkitModelChoice;
  readonly disabled?: boolean | undefined;
}): React.JSX.Element {
  return (
    <ComposerModelPicker
      models={choice.models}
      selectedModel={choice.selected}
      onSelectModel={choice.onSelect}
      disabled={disabled}
    />
  );
}
