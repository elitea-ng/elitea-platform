import type { ChangeEvent, ClipboardEvent } from 'react';
import { useRef, useState } from 'react';

import { applyEditorText, buildEditorText } from '../lib/skillEditorText';
import type { SkillHeaderConflict } from '../lib/skillImport';
import { brokenHeaderMessage } from '../lib/skillImport';
import type { SkillWriteInput } from '../model/types';

interface EditorView {
  readonly text: string;
  readonly name: string;
  readonly description: string;
  readonly instructions: string;
}

function viewOf(value: SkillWriteInput): EditorView {
  return {
    text: buildEditorText(value),
    name: value.name,
    description: value.description,
    instructions: value.instructions,
  };
}

/**
 * The Instructions editor's text and header handling (#3697, #3698). The text is
 * a view of Name, Description and the body. It is kept as typed, with the value
 * triple it stands for, so a keystroke in the header never rewrites the text
 * under the cursor; it is rebuilt only when the value moves for another reason
 * (a field edit, another record).
 */
export function useSkillEditorView(
  value: SkillWriteInput,
  onChange: (value: SkillWriteInput) => void,
  showErrors: boolean,
) {
  const [view, setView] = useState(() => viewOf(value));
  const [typed, setTyped] = useState(false);
  const [conflicts, setConflicts] = useState<readonly SkillHeaderConflict[]>([]);
  const pasted = useRef<string | undefined>(undefined);

  const inSync =
    view.name === value.name && view.description === value.description && view.instructions === value.instructions;
  if (!inSync) setView(viewOf(value));

  const changeInstructions = (event: ChangeEvent<HTMLInputElement>): void => {
    const text = event.target.value;
    const clipboard = pasted.current;
    pasted.current = undefined;
    const applied = applyEditorText(value, text, clipboard);
    const wasPasted = applied.pasted;
    if (applied.value.name !== value.name || applied.value.description !== value.description) setTyped(true);
    setConflicts(wasPasted ? applied.conflicts : []);
    setView(wasPasted ? viewOf(applied.value) : { ...viewOf(applied.value), text });
    onChange(applied.value);
  };

  // A conflict is offered only while its field still holds the value that was
  // kept: editing the field, or the form moving to another record, retires it.
  const activeConflicts = conflicts.filter((conflict) => value[conflict.field] === conflict.keptValue);

  const applyHeaderConflicts = (): void => {
    let next = value;
    for (const conflict of activeConflicts) next = { ...next, [conflict.field]: conflict.headerValue };
    setConflicts([]);
    onChange(next);
  };

  // Text typed without a header (select all, type a body) is composed back into
  // the header view when the editor loses focus: not per keystroke, which would
  // fight a user who deletes the header, and in one step, not as a flicker.
  const recompose = (): void => {
    setView(viewOf(value));
  };

  return {
    recompose,
    editorText: inSync ? view.text : buildEditorText(value),
    // Name and Description errors show early only once a header edit moved them;
    // the Instructions error shows early only for a broken header.
    fieldErrors: showErrors || typed,
    instructionsErrors: showErrors || brokenHeaderMessage(value.instructions) !== undefined,
    changeInstructions,
    markPasted: (event: ClipboardEvent<HTMLElement>): void => {
      pasted.current = event.clipboardData.getData('text');
    },
    activeConflicts,
    applyHeaderConflicts,
    dismissConflicts: (): void => {
      setConflicts([]);
    },
  };
}
