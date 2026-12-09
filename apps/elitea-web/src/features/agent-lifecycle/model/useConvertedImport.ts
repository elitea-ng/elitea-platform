import { useMemo } from 'react';

import { convertLegacyPipelines, type ConvertedImportDocument } from '../lib/importLegacyPipelines';
import { summarizeImportDocument } from '../lib/importSummary';
import type { ReadImportResult } from '../lib/importTypes';

/** The read file with its legacy pipelines converted, and the summary of what will be written. */
export interface ConvertedImport extends ConvertedImportDocument {
  readonly summary: ReturnType<typeof summarizeImportDocument>;
}

/**
 * Legacy pipelines are converted before the preview, so the preview shows
 * exactly what Import will write (issue 2930).
 */
export function useConvertedImport(pending: ReadImportResult | undefined): ConvertedImport | undefined {
  return useMemo(() => {
    if (pending === undefined) return undefined;
    const converted = convertLegacyPipelines(pending.document);
    return { ...converted, summary: summarizeImportDocument(converted.document, pending.skipped, pending.team) };
  }, [pending]);
}
