/**
 * Paste of a legacy pipeline into the YAML editor converts it (issue 2930).
 *
 * The conversion runs on the whole document right after a paste or a drop,
 * because that is how a pipeline from the legacy platform arrives; typing is
 * left alone, so an id half-typed with a space is never renamed under the
 * author's cursor. A converted document replaces the pasted text in the
 * editor as one more change, which reaches the store through the editor's own
 * change notification like any edit, and the notice says what changed before
 * anything is saved. **Undo conversion** puts back exactly what was pasted.
 *
 * A refused conversion leaves the pasted text as it is and says why.
 */
import { useCallback, useMemo, useRef, useState } from 'react';

import type { Extension } from '@codemirror/state';
import { EditorView } from '@codemirror/view';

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
  readonly view: EditorView;
  readonly text: string;
  readonly converted: string | undefined;
}

const isPaste = (update: { readonly transactions: readonly { isUserEvent: (event: string) => boolean }[] }): boolean =>
  update.transactions.some((transaction) => transaction.isUserEvent('input.paste') || transaction.isUserEvent('input.drop'));

/** Whether the notice has anything to say about `result`. */
function isReported(result: LegacyPipelineConversion): result is ReportedConversion {
  return result.status !== 'notPipeline' && (result.status !== 'unchanged' || result.warnings.length > 0);
}

export function useLegacyYamlPaste(): LegacyYamlPaste {
  const [conversion, setConversion] = useState<ReportedConversion>();
  const pastedRef = useRef<Pasted | undefined>(undefined);

  const extension = useMemo<Extension>(
    () =>
      EditorView.updateListener.of((update) => {
        if (!update.docChanged || !isPaste(update)) return;
        const text = update.state.doc.toString();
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
          pastedRef.current = { view, text, converted };
          setConversion(result);
        }, 0);
      }),
    [],
  );

  const undo = useCallback(() => {
    const pasted = pastedRef.current;
    if (pasted?.converted !== undefined && pasted.view.state.doc.toString() === pasted.converted) {
      pasted.view.dispatch({ changes: { from: 0, to: pasted.view.state.doc.length, insert: pasted.text }, userEvent: 'input.convert.undo' });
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
