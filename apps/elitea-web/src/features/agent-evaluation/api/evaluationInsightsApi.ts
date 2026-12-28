/**
 * The calls behind a run's insights and its Enhance with AI wizard, over the
 * GENERATED client, with the transport envelope unwrapped in one place (see
 * `evaluationRunsApi.ts` for why).
 *
 * ENHANCE WRITES NOTHING ITSELF. `enhanceRun` answers a proposal. Each accepted
 * fix is saved by `applyEnhancement` through the route that owns that write: a
 * new agent version, a dimension update, a dataset case update. So every
 * permission, and the agent release path, stay where they are.
 */
import { getEvaluationRunAnalytics } from '@/shared/api/generated/analytics/analytics';
import {
  enhanceEvalRun,
  getApplicationVersionDetail,
  listEvalRuns,
  saveApplicationNewVersion,
  updateApplicationVersion,
  updateEvalDatasetCase,
} from '@/shared/api/generated/applications/applications';
import type {
  AnalyticsEvaluationRun,
  ApplicationVersionDetail,
  EvalEnhanceProposal,
  EvalRun,
  SaveApplicationNewVersionBody,
  VersionWriteRequest,
} from '@/shared/api/generated/model';

import { draftVersionBody } from '@/shared/lib/versionDraft';

import { dimensionWriteInput, caseWriteInput, draftVersionName } from '../lib/enhanceApply';
import type { EvalDimension } from '../model/types';
import { updateEvalDimension } from './evaluationApi';
import { fetchEvalDataset } from './evaluationRunsApi';
import { type AgentId, type VersionId } from '@elitea/client-core/ids';

function body<T>(envelope: unknown): T {
  return (envelope as { readonly data: T }).data;
}

export async function fetchRunAnalytics(projectId: string, runId: string): Promise<AnalyticsEvaluationRun> {
  return body<AnalyticsEvaluationRun>(await getEvaluationRunAnalytics(projectId, runId));
}

/** Rows asked per page while looking for the previous run, and how many pages are read. */
const PREVIOUS_PAGE_SIZE = 200;
const PREVIOUS_MAX_PAGES = 5;

/**
 * The nearest earlier scored run of the same suite (dataset) that ran in the
 * SAME execution mode. Modes are not comparable: a one-call-per-case run and an
 * agent run measure different things, so a delta across them is a false
 * regression or improvement.
 *
 * The agent VERSION is deliberately NOT matched: comparing a new version
 * against the one before it is the point of the comparison. The card names the
 * run and its version so the reader sees what the delta is against.
 *
 * The server filters by suite, agent and "scored" (`before_run_id`,
 * `scored_only`) and not by mode, so the mode is matched here, page by page,
 * walking back through older runs until one fits or the bounded history (1000
 * runs) is read. A server-side mode filter would remove the walk; it needs an
 * API contract change, so it is left as the follow-up.
 */
export async function fetchPreviousScoredRun(projectId: string, run: EvalRun): Promise<EvalRun | undefined> {
  const base = {
    dataset_id: run.dataset_id,
    scored_only: true,
    limit: PREVIOUS_PAGE_SIZE,
    ...(run.application_id === null || run.application_id === undefined ? {} : { application_id: run.application_id }),
  };
  let before = run.id;
  for (let page = 0; page < PREVIOUS_MAX_PAGES; page += 1) {
    const { rows } = body<{ readonly rows: EvalRun[] }>(await listEvalRuns(projectId, { ...base, before_run_id: before }));
    const match = rows.find((row) => row.execution_mode === run.execution_mode);
    if (match !== undefined) return match;
    const last = rows.at(-1);
    if (last === undefined || rows.length < PREVIOUS_PAGE_SIZE) return undefined;
    before = last.id;
  }
  return undefined;
}

export async function requestEnhancement(projectId: string, runId: string): Promise<EvalEnhanceProposal> {
  return body<EvalEnhanceProposal>(await enhanceEvalRun(projectId, runId));
}

/** What the reviewer accepted. */
export interface Acceptance {
  readonly instructions: boolean;
  /**
   * How the instruction fix is saved (issue 4161): a new draft version with this
   * name (empty reads as the generated name), or an update of the pinned version
   * itself. In place is for a version that is itself an unreleased draft; the
   * server refuses any other.
   */
  readonly version: VersionSave;
  readonly dimensionIds: ReadonlySet<string>;
  readonly caseIds: ReadonlySet<string>;
}

export type VersionSave = { readonly mode: 'new'; readonly name: string } | { readonly mode: 'in_place' };

type AppliedKind = 'instructions' | 'dimension' | 'case';

/** One accepted fix and what happened to it. `error` is set when the write was refused. */
export interface AppliedFix {
  readonly kind: AppliedKind;
  /** The id the fix is keyed by: `instructions`, a dimension id or a case id. */
  readonly id: string;
  readonly label: string;
  readonly error?: unknown;
  /** The version an instruction patch created, or rewrote when `inPlace` is set. */
  readonly version?: ApplicationVersionDetail;
  readonly inPlace?: boolean;
}

async function attempt(
  kind: AppliedKind,
  id: string,
  label: string,
  write: () => Promise<ApplicationVersionDetail | undefined>,
): Promise<AppliedFix> {
  try {
    const version = await write();
    return version === undefined ? { kind, id, label } : { kind, id, label, version };
  } catch (error) {
    return { kind, id, label, error };
  }
}

async function applyInstructionPatch(
  projectId: string,
  proposal: EvalEnhanceProposal,
  save: VersionSave,
): Promise<ApplicationVersionDetail | undefined> {
  const patch = proposal.instruction_patch;
  if (patch === null || patch === undefined) return undefined;
  const applicationId = proposal.application_id;
  const versionId = proposal.application_version_id;
  if (applicationId === null || applicationId === undefined || versionId === null || versionId === undefined) {
    throw new Error('The run is not pinned to an agent version.');
  }
  // The PINNED version is the base, not the agent's current one: the patch was
  // written against what the run scored.
  const base = body<ApplicationVersionDetail>(await getApplicationVersionDetail(projectId, applicationId, versionId));
  if (save.mode === 'in_place') {
    // Rewrites the pinned version itself. A finished run of this version keeps
    // its results, but the text it ran with is gone. The server refuses a
    // published or embedded version; its reason is shown as it is.
    const updated = await updateApplicationVersion(projectId, applicationId, versionId, {
      ...draftVersionBody(base, patch.instructions),
      name: base.name,
    } satisfies VersionWriteRequest);
    return body<ApplicationVersionDetail>(updated);
  }
  const created = await saveApplicationNewVersion(projectId, applicationId, {
    ...draftVersionBody(base, patch.instructions),
    name: save.name.trim() === '' ? draftVersionName(proposal.run_id) : save.name.trim(),
    copy_skills_from_version_id: versionId,
    copy_tools_from_version_id: versionId,
  } satisfies SaveApplicationNewVersionBody);
  return body<ApplicationVersionDetail>(created);
}

/**
 * Saves the accepted fixes one by one, in a fixed order, and reports each. A
 * refused write does not stop the others: they are independent, and the review
 * step shows which were saved and which were not.
 */
export async function applyEnhancement(
  projectId: string,
  proposal: EvalEnhanceProposal,
  accepted: Acceptance,
  library: readonly EvalDimension[],
): Promise<AppliedFix[]> {
  const applied: AppliedFix[] = [];
  if (accepted.instructions && proposal.instruction_patch !== null && proposal.instruction_patch !== undefined) {
    const fix = await attempt('instructions', 'instructions', 'instructions', () => applyInstructionPatch(projectId, proposal, accepted.version));
    applied.push({ ...fix, inPlace: accepted.version.mode === 'in_place' });
  }
  for (const change of proposal.dimension_changes) {
    if (!accepted.dimensionIds.has(change.dimension_id)) continue;
    applied.push(
      await attempt('dimension', change.dimension_id, change.dimension_name, async () => {
        const row = library.find((dimension) => dimension.id === change.dimension_id);
        if (row === undefined) throw new Error('The dimension is no longer in the library.');
        await updateEvalDimension(projectId, row.id, dimensionWriteInput(row, change));
        return undefined;
      }),
    );
  }
  for (const change of proposal.dataset_changes) {
    if (!accepted.caseIds.has(change.case_id)) continue;
    applied.push(
      await attempt('case', change.case_id, change.case_id, async () => {
        const dataset = await fetchEvalDataset(projectId, change.dataset_id);
        const row = dataset.cases.find((testCase) => testCase.id === change.case_id);
        if (row === undefined) throw new Error('The case is no longer in the dataset.');
        await updateEvalDatasetCase(projectId, change.dataset_id, change.case_id, caseWriteInput(row, change));
        return undefined;
      }),
    );
  }
  return applied;
}

/** What the wizard reads of the pinned version: the text to diff against, and whether it may be updated in place. */
export interface VersionBase {
  readonly instructions: string;
  readonly status: string;
  readonly name: string;
}

export async function fetchVersionBase(projectId: string, applicationId: AgentId, versionId: VersionId): Promise<VersionBase> {
  const detail = body<ApplicationVersionDetail>(await getApplicationVersionDetail(projectId, applicationId, versionId));
  return { instructions: detail.instructions ?? '', status: detail.status, name: detail.name };
}
