/**
 * Asking for the estimate of a run before the run starts (issue 3889).
 *
 * THE ESTIMATE IS `run_ingestion` WITH `estimate_only`. The engine clones the
 * source and counts what a run would read, with no model call and nothing
 * written, so the facade expands the source exactly as it does for the run and
 * the stored scope applies to both. It takes as long as the clone, which is
 * why it waits far longer than a read does.
 *
 * IT IS NOT A QUERY. It is asked once, on the click that would have started
 * the run; a query would ask again on every refocus, and each answer is a
 * clone.
 */
import { useCallback, useEffect, useRef, useState } from 'react';

import { INVENTORY_FAMILY, runInventoryTool, type InventoryTarget } from '@/entities/inventory';
import { t } from '@/shared/i18n';

import { readEstimate, type IngestionEstimate } from '../lib/estimate';
import { sourceRowId } from '../lib/sourceRowId';

/**
 * How long the estimate may take: the engine's clone timeout (ten minutes by
 * default) and the selection after it.
 */
const ESTIMATE_TIMEOUT_MS = 15 * 60_000;
/** How often the estimate's invocation is polled. */
const ESTIMATE_POLL_INTERVAL_MS = 2000;

/** One estimate request, and what came back. */
export interface EstimateState {
  /** The source the estimate is for, or null when none was asked. */
  readonly sourceId: string | null;
  readonly isPending: boolean;
  /** The numbers; null while pending, on an error, or for an engine without an estimate. */
  readonly estimate: IngestionEstimate | null;
  /** The engine's own text when it answered no numbers. */
  readonly text: string;
  readonly error: string | null;
}

/** The estimate request controller. */
export interface IngestionEstimateRequest extends EstimateState {
  readonly request: (sourceToolkitId: string) => void;
  readonly clear: () => void;
}

const IDLE: EstimateState = { sourceId: null, isPending: false, estimate: null, text: '', error: null };

export function useIngestionEstimate(target: InventoryTarget): IngestionEstimateRequest {
  const [state, setState] = useState<EstimateState>(IDLE);
  // The request a later click or a close replaced: its answer is dropped, and
  // its polling stops.
  const abortRef = useRef<AbortController | null>(null);

  // Leaving the screen ends the estimate: nobody is left to read it.
  useEffect(
    () => () => {
      abortRef.current?.abort();
    },
    [],
  );

  const clear = useCallback(() => {
    abortRef.current?.abort();
    abortRef.current = null;
    setState(IDLE);
  }, []);

  const request = useCallback(
    (sourceToolkitId: string) => {
      abortRef.current?.abort();
      const controller = new AbortController();
      abortRef.current = controller;
      setState({ ...IDLE, sourceId: sourceToolkitId, isPending: true });
      runInventoryTool(
        target,
        INVENTORY_FAMILY,
        'run_ingestion',
        // A number: the facade reads the source as a row id (issue 3901).
        { toolkit_id: sourceRowId(sourceToolkitId), estimate_only: true, output_format: 'json' },
        {
          signal: controller.signal,
          intervalMs: ESTIMATE_POLL_INTERVAL_MS,
          timeoutMs: ESTIMATE_TIMEOUT_MS,
          // A replaced, closed or unmounted estimate stops its clone on the
          // engine too, not only the polling here.
          cancelOnAbort: true,
        },
      )
        .then((run) => {
          if (controller.signal.aborted) return;
          setState({
            ...IDLE,
            sourceId: sourceToolkitId,
            estimate: readEstimate(run.document),
            text: run.text,
          });
        })
        .catch((reason: unknown) => {
          if (controller.signal.aborted) return;
          setState({
            ...IDLE,
            sourceId: sourceToolkitId,
            error:
              reason instanceof Error
                ? reason.message
                : t('inventory.estimate.failed', 'The estimate could not be read.'),
          });
        });
    },
    [target],
  );

  return { ...state, request, clear };
}
