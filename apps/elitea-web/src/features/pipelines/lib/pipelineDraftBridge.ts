/**
 * What the AI draft dialog (`widgets/pipeline-ai-draft`) may do to, and read
 * from, the pipeline editor (ADR-0037 amendment 1).
 *
 * `applyPipelineDraftToEditor` writes the draft into the editor's UNSAVED
 * buffer and nothing else: the YAML store's current text and its parsed
 * document. The "saved" snapshot (`initYamlCode`) is left alone, so the editor
 * shows the draft as an unsaved change, Discard returns to the saved version,
 * and nothing reaches the server until the person saves through the normal
 * version routes. The canvas is told to rebuild (`resetFlag`), as it is on
 * every load. In the YAML view the text arrives as one edit of the editor's own
 * history, so one undo step takes it back.
 */
import { usePipelineYamlStore } from '../model/pipelineYamlStore';
import { useSelectedNodeIds } from '../model/flowNodeSelectorStore';

/** The write: the draft goes into the editor buffer. False, with the buffer untouched, when the text cannot be read as a pipeline. */
function applyPipelineDraftToEditor(instructions: string): boolean {
  try {
    // The store parses before it writes, so a refusal leaves the buffer as it was.
    usePipelineYamlStore.getState().parsePipelineYamlCode(instructions);
  } catch {
    return false;
  }
  usePipelineYamlStore.setState({ resetFlag: true });
  return true;
}

export interface PipelineDraftEditor {
  /** Puts a draft's YAML into the editor's unsaved buffer; false, with the buffer untouched, when it cannot be read as a pipeline. */
  readonly apply: (instructions: string) => boolean;
  /** The buffer's text differs from the last loaded or saved text (comments and layout count): applying a draft would replace edits that are not saved. */
  readonly hasUnsavedEdits: boolean;
  /** The nodes selected on the canvas, to be sent as the scope of a pipeline too large to send whole. */
  readonly selectedNodeIds: readonly string[];
}

export function usePipelineDraftEditor(): PipelineDraftEditor {
  const yamlCode = usePipelineYamlStore((state) => state.yamlCode);
  const initYamlCode = usePipelineYamlStore((state) => state.initYamlCode);
  return {
    apply: applyPipelineDraftToEditor,
    // The TEXT is compared, not its meaning: a comment or a formatting edit is still an edit that Apply would drop.
    hasUnsavedEdits: yamlCode !== initYamlCode,
    selectedNodeIds: useSelectedNodeIds(),
  };
}
