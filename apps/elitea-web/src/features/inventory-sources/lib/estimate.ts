/**
 * Reading the estimate `run_ingestion` answers with `estimate_only` (issue
 * 3889).
 *
 * The engine clones the source, selects its files with the stored scope,
 * compares them with the last completed run and chunks the files a run would
 * read, with no model call (`ingest/estimate.rs`). Its JSON document is read
 * here. A document without the numbers (an engine older than the estimate
 * answers the ingestion's own text) reads as `null`: the screen then says it
 * has no estimate, and it does not invent one.
 */

/** What one run of a source would do. */
export interface IngestionEstimate {
  /** Files the run reads: selected, and new or changed. */
  readonly files: number;
  /** Selected files, changed or not. */
  readonly filesSelected: number;
  /** Bytes of text of the files the run reads. */
  readonly bytes: number;
  readonly chunks: number;
  /** An upper bound: two per chunk and one per file sent to the model. */
  readonly modelCalls: number;
  /** The deployment's confirmation threshold. */
  readonly thresholdFiles: number;
  readonly thresholdChunks: number;
  /** True when the run is above the threshold and must be confirmed. */
  readonly confirmationRequired: boolean;
}

/** A count the document holds, or `NaN` when it holds none. */
function count(document: Record<string, unknown>, key: string): number {
  const value = document[key];
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : Number.NaN;
}

function objectOf(value: unknown): Record<string, unknown> {
  return typeof value === 'object' && value !== null ? (value as Record<string, unknown>) : {};
}

/** The estimate in a tool's JSON document, or `null` when it holds none. */
export function readEstimate(document: Record<string, unknown> | undefined): IngestionEstimate | null {
  if (document === undefined) return null;
  const limits = objectOf(document['threshold']);
  const estimate: IngestionEstimate = {
    files: count(document, 'files'),
    filesSelected: count(document, 'files_selected'),
    bytes: count(document, 'bytes'),
    chunks: count(document, 'chunks'),
    modelCalls: count(document, 'model_calls'),
    thresholdFiles: count(limits, 'files'),
    thresholdChunks: count(limits, 'chunks'),
    confirmationRequired: document['confirmation_required'] === true,
  };
  const numbers = Object.values(estimate).filter((value) => typeof value === 'number');
  return numbers.some((value) => Number.isNaN(value)) ? null : estimate;
}

/**
 * Bytes as the estimate shows them: `12.3 MB`.
 *
 * THE ENGINE'S ARITHMETIC (`human_bytes` in `ingest/estimate.rs`): whole
 * numbers, TRUNCATED to tenths, so the dialog and an agent's refusal name the
 * same size for the same run.
 */
export function formatBytes(bytes: number): string {
  const units = ['KB', 'MB', 'GB', 'TB'];
  const whole = Math.max(0, Math.floor(bytes));
  if (whole < 1024) return `${String(whole)} bytes`;
  let unit = 0;
  let tenths = Math.floor((whole * 10) / 1024);
  let value = Math.floor(whole / 1024);
  while (value >= 1024 && unit + 1 < units.length) {
    tenths = Math.floor((value * 10) / 1024);
    value = Math.floor(value / 1024);
    unit += 1;
  }
  return `${String(Math.floor(tenths / 10))}.${String(tenths % 10)} ${units[unit] ?? 'TB'}`;
}
