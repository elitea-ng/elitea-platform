/**
 * The authoring calls of issues 4137, 4138 and 4139, over the generated
 * client: import cases from a file, list chat turns, add a case from one turn,
 * and draft dimensions with AI. `body<T>()` unwraps the transport envelope, for
 * the reason `evaluationRunsApi.ts` gives.
 */
import {
  addEvalDatasetCaseFromTurn,
  generateEvalDimensions,
  importEvalDatasetCases,
  listEvalCaseSources,
} from '@/shared/api/generated/applications/applications';
import type {
  EvalCaseSourceList,
  EvalDatasetCase,
  EvalDatasetImportResult,
  EvalDimensionDrafts,
} from '@/shared/api/generated/model';

function body<T>(envelope: unknown): T {
  return (envelope as { readonly data: T }).data;
}

export type CaseSourceKind = 'chats' | 'runs';

export interface CaseSourceQuery {
  readonly kind: CaseSourceKind;
  readonly query: string;
  readonly offset: number;
}

export const CASE_SOURCE_PAGE_SIZE = 20;

export async function importCases(projectId: string, datasetId: string, file: File): Promise<EvalDatasetImportResult> {
  return body<EvalDatasetImportResult>(await importEvalDatasetCases(projectId, datasetId, { file }));
}

export async function fetchCaseSources(
  projectId: string,
  applicationId: number,
  { kind, query, offset }: CaseSourceQuery,
): Promise<EvalCaseSourceList> {
  const params = { kind, limit: CASE_SOURCE_PAGE_SIZE, offset, ...(query === '' ? {} : { query }) };
  return body<EvalCaseSourceList>(await listEvalCaseSources(projectId, applicationId, params));
}

/** Only the id of the answer is sent. The server reads the text itself. */
export async function addCaseFromTurn(projectId: string, datasetId: string, messageId: string): Promise<EvalDatasetCase> {
  return body<EvalDatasetCase>(await addEvalDatasetCaseFromTurn(projectId, datasetId, { message_id: messageId }));
}

export async function draftDimensions(
  projectId: string,
  applicationVersionId: number,
  description: string,
): Promise<EvalDimensionDrafts> {
  const request = {
    application_version_id: applicationVersionId,
    ...(description === '' ? {} : { user_description: description }),
  };
  return body<EvalDimensionDrafts>(await generateEvalDimensions(projectId, request));
}
