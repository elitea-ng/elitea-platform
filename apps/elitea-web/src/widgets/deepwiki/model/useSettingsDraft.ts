/**
 * The settings panel's one document (DWIKI-010, issue 3994 L8): the JSON
 * text, its parse, and the two ways it changes — typed into the editor, or
 * rewritten by a control (the form's fields, the folder picker).
 *
 * THE EDITOR'S TEXT IS READ LIVE. `draft` is CodeMirror's DEBOUNCED mirror
 * (30 ms); a control acting inside that window on `draft` would discard the
 * last thing typed, and a Save would judge the previous document — the
 * journey caught exactly that. `current()` reads CodeMirror itself.
 *
 * AN ECHO IS NOT AN EDIT. A programmatic write comes back through the same
 * debounced `onChange` a keystroke uses; read as an edit it cleared the
 * "Settings saved" notice a moment after a save. `writtenRef` tells the two
 * apart.
 */
import { useMemo, useRef, useState } from 'react';

import type { ToolkitSettings } from '@/entities/wiki';
import { parseSettingsDraft, type ParsedSettings } from '@/features/wiki-settings';
import type { CodeMirrorEditorHandle } from '@/shared/ui/CodeMirrorEditor';

export function useSettingsDraft(settings: ToolkitSettings) {
  const [draft, setDraft] = useState(() => JSON.stringify(settings, null, 2));
  const [saved, setSaved] = useState(false);
  const parsed = useMemo(() => parseSettingsDraft(draft), [draft]);
  const editorRef = useRef<CodeMirrorEditorHandle>(null);
  const writtenRef = useRef<string | null>(null);

  /** The editor's text as it is NOW, and its parse. */
  const current = (): { readonly text: string; readonly parsed: ParsedSettings } => {
    const text = editorRef.current?.getCode() ?? draft;
    return { text, parsed: text === draft ? parsed : parseSettingsDraft(text) };
  };

  /** Replace the document with `change(document)`; nothing while the text does not parse. */
  const rewrite = (change: (document: ToolkitSettings) => ToolkitSettings): void => {
    const now = current().parsed;
    if (now.settings === null) return;
    const next = JSON.stringify(change(now.settings), null, 2);
    writtenRef.current = next;
    editorRef.current?.setCode(next);
    setDraft(next);
    setSaved(false);
  };

  /** The editor's debounced change: a keystroke, or the echo of `rewrite`. */
  const accept = (next: string): void => {
    setDraft(next);
    if (next === writtenRef.current) return;
    setSaved(false);
  };

  /** Bring `draft` up to the editor before a save, and return what to save. */
  const settle = (): ParsedSettings => {
    const now = current();
    if (now.text !== draft) {
      setDraft(now.text);
      setSaved(false);
    }
    return now.parsed;
  };

  return { draft, parsed, editorRef, saved, setSaved, rewrite, accept, settle };
}
