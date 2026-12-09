/**
 * Import converts a pipeline exported from the legacy platform (issue 2930).
 *
 * Every pipeline version's YAML (`instructions`) goes through the same
 * conversion paste uses (`shared/lib/legacyPipelineYaml.ts`) before the
 * preview is drawn, so the preview reports exactly what will be written, and
 * Cancel leaves nothing behind. A pipeline the conversion refuses blocks the
 * import with the reason and the node named: importing it as written would
 * store a pipeline the runtime cannot run.
 */
import { convertLegacyPipelineYaml, type LegacyPipelineConversion } from '@/shared/lib/legacyPipelineYaml';

import type { EntityExportDocument } from '../api/lifecycleApi';

type Rec = Record<string, unknown>;

/** One pipeline version the conversion has something to say about. */
export interface LegacyPipelineReport {
  /** The pipeline's name, and the version's when the entry carries several. */
  readonly name: string;
  readonly conversion: Exclude<LegacyPipelineConversion, { status: 'notPipeline' }>;
}

export interface ConvertedImportDocument {
  readonly document: EntityExportDocument;
  readonly reports: readonly LegacyPipelineReport[];
  /** A pipeline in the file could not be converted safely: the import must not run. */
  readonly blocked: boolean;
}

const isRecord = (value: unknown): value is Rec => value !== null && typeof value === 'object' && !Array.isArray(value);

function reportName(entry: Rec, version: Rec, versions: number, index: number): string {
  const name = typeof entry['name'] === 'string' && entry['name'].trim() !== '' ? entry['name'].trim() : `#${String(index + 1)}`;
  return versions > 1 && typeof version['name'] === 'string' ? `${name} (${version['name']})` : name;
}

function isReported(conversion: LegacyPipelineConversion): conversion is LegacyPipelineReport['conversion'] {
  return conversion.status !== 'notPipeline' && (conversion.status !== 'unchanged' || conversion.warnings.length > 0);
}

function convertEntry(entry: unknown, index: number, reports: LegacyPipelineReport[]): unknown {
  if (!isRecord(entry) || !Array.isArray(entry['versions'])) return entry;
  const versions = entry['versions'] as unknown[];
  let changed = false;
  const next = versions.map((version) => {
    if (!isRecord(version) || version['agent_type'] !== 'pipeline' || typeof version['instructions'] !== 'string') return version;
    const conversion = convertLegacyPipelineYaml(version['instructions']);
    if (isReported(conversion)) reports.push({ name: reportName(entry, version, versions.length, index), conversion });
    if (conversion.status !== 'converted') return version;
    changed = true;
    return { ...version, instructions: conversion.yaml };
  });
  return changed ? { ...entry, versions: next } : entry;
}

/** `document` with every legacy pipeline converted, and what the preview reports about it. */
export function convertLegacyPipelines(document: EntityExportDocument): ConvertedImportDocument {
  if (document.applications === undefined) return { document, reports: [], blocked: false };
  const reports: LegacyPipelineReport[] = [];
  const applications = document.applications.map((entry, index) => convertEntry(entry, index, reports));
  return {
    document: { ...document, applications },
    reports,
    blocked: reports.some((report) => report.conversion.status === 'refused'),
  };
}
