import type { ChangeEvent } from 'react';
import { useRef, useState } from 'react';

import { applyEditorText, buildEditorText } from '../lib/skillEditorText';
import type { SkillHeaderConflict } from '../lib/skillImport';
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
  const pasted = useRef(false);

  const inSync =
    view.name === value.name && view.description === value.description && view.instructions === value.instructions;
  if (!inSync) setView(viewOf(value));

  const changeInstructions = (event: ChangeEvent<HTMLInputElement>): void => {
    const text = event.target.value;
    const wasPasted = pasted.current;
    pasted.current = false;
    const applied = applyEditorText(value, text, wasPasted);
    setTyped(true);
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

  return {
    editorText: inSync ? view.text : buildEditorText(value),
    fieldErrors: showErrors || typed,
    changeInstructions,
    markPasted: (): void => {
      pasted.current = true;
    },
    activeConflicts,
    applyHeaderConflicts,
    dismissConflicts: (): void => {
      setConflicts([]);
    },
  };
}
