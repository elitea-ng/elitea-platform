/**
 * Paste of a legacy pipeline into the YAML editor converts it (issue 2930).
 *
 * The conversion runs right after a paste or a drop that makes up the whole
 * document (pasted into an empty editor, or over a full selection), because
 * that is how a pipeline from the legacy platform arrives. A snippet pasted
 * into a pipeline being written is left alone, and so is typing, so nothing
 * is renamed or filled in under the author's cursor. A converted document replaces the pasted text in the
 * editor as one more change, which reaches the store through the editor's own
 * change notification like any edit, and the notice says what changed before
 * anything is saved. **Undo conversion** puts back exactly what was pasted,
 * in whichever editor (inline or full screen) now shows the converted text.
 *
 * A refused conversion leaves the pasted text as it is and says why.
 */
import { useCallback, useMemo, useRef, useState } from 'react';

import type { Extension } from '@codemirror/state';
import type { ViewUpdate } from '@codemirror/view';
import { EditorView, ViewPlugin } from '@codemirror/view';

import { convertLegacyPipelineYaml, type LegacyPipelineConversion } from '@/shared/lib/legacyPipelineYaml';

/** A conversion the notice reports: everything but the two silent outcomes. */
export type ReportedConversion = Exclude<LegacyPipelineConversion, { status: 'notPipeline' }>;

export interface LegacyYamlPaste {
  readonly extension: Extension;
  readonly conversion: ReportedConversion | undefined;
  /** Restores the text as pasted. Only offered after a conversion. */
  readonly undo: () => void;
  readonly dismiss: () => void;
}

interface Pasted {
  readonly text: string;
  readonly converted: string | undefined;
}

const isPaste = (update: ViewUpdate): boolean =>
  update.transactions.some((transaction) => transaction.isUserEvent('input.paste') || transaction.isUserEvent('input.drop'));

/** Whether the pasted text is the whole document: a pipeline arriving, not a snippet added to one. */
function isWholeDocumentPaste(update: ViewUpdate, text: string): boolean {
  const inserted: string[] = [];
  update.changes.iterChanges((_fromA, _toA, _fromB, _toB, insert) => inserted.push(insert.toString()));
  return inserted.join('').trim() === text.trim();
}

/** Whether the notice has anything to say about `result`. */
function isReported(result: LegacyPipelineConversion): result is ReportedConversion {
  return result.status !== 'notPipeline' && (result.status !== 'unchanged' || result.warnings.length > 0);
}

export function useLegacyYamlPaste(): LegacyYamlPaste {
  const [conversion, setConversion] = useState<ReportedConversion>();
  const pastedRef = useRef<Pasted | undefined>(undefined);
  // The inline and the full-screen editor share this hook and are mounted and destroyed on toggle.
  const liveViewsRef = useRef(new Set<EditorView>());

  const extension = useMemo<Extension>(
    () => [
      ViewPlugin.define((view) => {
        liveViewsRef.current.add(view);
        return { destroy: () => liveViewsRef.current.delete(view) };
      }),
      EditorView.updateListener.of((update) => {
        if (!update.docChanged || !isPaste(update)) return;
        const text = update.state.doc.toString();
        if (!isWholeDocumentPaste(update, text)) return;
        const result = convertLegacyPipelineYaml(text);
        if (!isReported(result)) {
          pastedRef.current = undefined;
          setConversion(undefined);
          return;
        }
        const { view } = update;
        // A listener may not dispatch during the update it observes.
        setTimeout(() => {
          if (view.state.doc.toString() !== text) return;
          const converted = result.status === 'converted' ? result.yaml : undefined;
          if (converted !== undefined) view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: converted }, userEvent: 'input.convert' });
          pastedRef.current = { text, converted };
          setConversion(result);
        }, 0);
      }),
    ],
    [],
  );

  const undo = useCallback(() => {
    const pasted = pastedRef.current;
    const { converted } = pasted ?? {};
    const view = [...liveViewsRef.current].reverse().find((live) => live.state.doc.toString() === converted);
    if (pasted !== undefined && view !== undefined) {
      view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: pasted.text }, userEvent: 'input.convert.undo' });
    }
    pastedRef.current = undefined;
    setConversion(undefined);
  }, []);

  const dismiss = useCallback(() => {
    pastedRef.current = undefined;
    setConversion(undefined);
  }, []);

  return { extension, conversion, undo, dismiss };
}
