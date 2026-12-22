/**
 * The trajectory of a run's cases (issue 2011, step B): the steps and tool calls
 * of each case, built from the per-step run evidence the orchestrator copied
 * into the result evidence (`evidence.trajectory`) when the case ran as a real
 * agent run (execution mode `runtime_plane`).
 *
 * ABSENCE IS NOT ZERO. A case with no trajectory in its evidence (a
 * predict_blocking run, or a case whose agent run could not start) is not "0
 * steps": it is left out of the figures, and the card says how many cases it
 * measured. Nothing here is computed for a run that has no trajectory at all.
 */
import type { EvalRunResult } from '@/shared/api/generated/model';

import { percentile } from './runInsights';

export interface TrajectoryItem {
  readonly seq: number;
  readonly kind: string;
  readonly name: string;
  readonly toolkitId: string | undefined;
  readonly durationMs: number | undefined;
  readonly error: string | undefined;
  readonly output: string | undefined;
  /** The arguments of a tool call, masked and cut by the server (issue 4147). */
  readonly input: string | undefined;
  /** 0 for the run's own agent, 1 for its sub-agent; `undefined` when the run did not record it (issue 4154). */
  readonly agentDepth: number | undefined;
  readonly agent: string | undefined;
  /** The step that started this step's agent. */
  readonly parentSeq: number | undefined;
}

/** A step and the sub-agent steps it started. */
export interface StepNode {
  readonly item: TrajectoryItem;
  readonly children: readonly StepNode[];
}

/** Steps in a row that share one agent, or a plain list when the run names no agents. */
export interface StepGroup {
  /** The sub-agent whose parent step is not known; `undefined` for the normal list. */
  readonly orphanOf: { readonly agent: string | undefined } | undefined;
  readonly nodes: readonly StepNode[];
}

interface ToolFigures {
  readonly kind: string | undefined;
  readonly name: string;
  readonly toolkitId: string | undefined;
  readonly calls: number;
  readonly errors: number;
}

/**
 * What the guardrails did to one case's run (`evidence.guardrail`, issue 2192):
 * LLM gateway verdicts that blocked, masked or warned, and governance gates
 * (sensitive-tool approval requests). Absent when the verdicts were not read.
 */
export interface CaseGuardrail {
  readonly events: number;
  readonly blocked: number;
  readonly masked: number;
  readonly warned: number;
  readonly gated: number;
  /** The run had more verdicts than one read returns: the counts are a lower bound. */
  readonly truncated: boolean;
}

/** A case with a step-limit end or guardrail events whose run recorded no steps: no trajectory, so no row of its own. */
export interface UntrackedCase {
  readonly caseId: string;
  readonly input: string | undefined;
  readonly stepLimit: boolean;
  readonly guardrail: CaseGuardrail | undefined;
}

export interface CaseTrajectory {
  readonly caseId: string;
  /** What the case asked, for a row label. */
  readonly input: string | undefined;
  readonly steps: number;
  readonly modelCalls: number;
  readonly toolCalls: number;
  readonly toolErrors: number;
  readonly retries: number;
  /** Unique tools the case used; `undefined` for a case stored before issue 2192. */
  readonly distinctTools: number | undefined;
  /** Repeats of an identical, already successful call; `undefined` as above. */
  readonly redundantCalls: number | undefined;
  readonly guardrail: CaseGuardrail | undefined;
  readonly tools: readonly ToolFigures[];
  readonly items: readonly TrajectoryItem[];
  /** True when the step list was cut; the counts still cover every step. */
  readonly truncated: boolean;
  readonly timedOut: boolean;
  readonly stepLimit: boolean;
  /** Duration of the last model step of the case's own agent; `undefined` is Unknown (issue 4149). */
  readonly finalAnswerMs: number | undefined;
}

export interface TrajectorySummary {
  readonly cases: readonly CaseTrajectory[];
  /** Mean of the distinct tools per case, over the cases that recorded it. */
  readonly distinctToolsPerCase: number | undefined;
  /** Unique tools used by any case of the run. */
  readonly distinctToolsInRun: number | undefined;
  readonly redundantCalls: number | undefined;
  /** Redundant calls over the tool calls of the cases that recorded them (0..1). */
  readonly redundantShare: number | undefined;
  /** Guardrail events over the cases whose verdicts were read; `undefined` when none were. */
  readonly guardrailEvents: number | undefined;
  readonly guardrailCases: number;
  /** Some case's guardrail figures are a lower bound (its verdicts were cut). */
  readonly guardrailTruncated: boolean;
  /** Cases that recorded distinct tools and redundant calls, of the measured ones. */
  readonly countersRecorded: number;
  readonly untracked: readonly UntrackedCase[];
  /** Cases that ended at the step limit, of every case of the run. */
  readonly stepLimitCases: number;
  readonly stepLimitCaseIds: readonly string[];
  readonly totalCases: number;
  readonly stepsP50: number | undefined;
  readonly stepsP95: number | undefined;
  readonly toolCalls: number;
  readonly toolErrors: number;
  readonly retries: number;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function count(record: Record<string, unknown>, key: string): number | undefined {
  const value = record[key];
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : undefined;
}

function text(record: Record<string, unknown>, key: string): string | undefined {
  const value = record[key];
  return typeof value === 'string' && value !== '' ? value : undefined;
}

function parseGuardrail(raw: unknown): CaseGuardrail | undefined {
  if (!isRecord(raw)) return undefined;
  const events = count(raw, 'events');
  if (events === undefined) return undefined;
  return {
    events,
    blocked: count(raw, 'blocked') ?? 0,
    masked: count(raw, 'masked') ?? 0,
    warned: count(raw, 'warned') ?? 0,
    gated: count(raw, 'gated') ?? 0,
    truncated: raw['truncated'] === true,
  };
}

function parseItem(raw: unknown): TrajectoryItem | undefined {
  if (!isRecord(raw)) return undefined;
  return {
    seq: count(raw, 'seq') ?? 0,
    kind: text(raw, 'kind') ?? '',
    name: text(raw, 'name') ?? '',
    toolkitId: text(raw, 'toolkit_id'),
    durationMs: count(raw, 'duration_ms'),
    error: text(raw, 'error'),
    output: text(raw, 'output'),
    input: text(raw, 'input'),
    agentDepth: count(raw, 'agent_depth'),
    agent: text(raw, 'agent'),
    parentSeq: count(raw, 'parent_seq'),
  };
}

function parseTool(raw: unknown): ToolFigures | undefined {
  if (!isRecord(raw)) return undefined;
  return {
    kind: text(raw, 'kind'),
    name: text(raw, 'name') ?? '',
    toolkitId: text(raw, 'toolkit_id'),
    calls: count(raw, 'calls') ?? 0,
    errors: count(raw, 'errors') ?? 0,
  };
}

function list<T>(raw: unknown, parse: (entry: unknown) => T | undefined): T[] {
  if (!Array.isArray(raw)) return [];
  return raw.flatMap((entry) => {
    const parsed = parse(entry);
    return parsed === undefined ? [] : [parsed];
  });
}

type CaseCounts = Pick<CaseTrajectory, 'modelCalls' | 'toolCalls' | 'toolErrors' | 'retries' | 'distinctTools' | 'redundantCalls'>;

function parseCounts(raw: Record<string, unknown>): CaseCounts {
  return {
    modelCalls: count(raw, 'model_calls') ?? 0,
    toolCalls: count(raw, 'tool_calls') ?? 0,
    toolErrors: count(raw, 'tool_errors') ?? 0,
    retries: count(raw, 'retries') ?? 0,
    distinctTools: count(raw, 'distinct_tools'),
    redundantCalls: count(raw, 'redundant_calls'),
  };
}

/** One case's trajectory from a result's evidence, or `undefined` when it has none. */
function parseCase(result: EvalRunResult): CaseTrajectory | undefined {
  const evidence: Record<string, unknown> | undefined = result.evidence;
  const raw = evidence?.['trajectory'];
  if (!isRecord(raw)) return undefined;
  const steps = count(raw, 'steps');
  if (steps === undefined) return undefined;
  const input = evidence?.['input'];
  return {
    caseId: result.dataset_case_id,
    input: typeof input === 'string' ? input : undefined,
    steps,
    ...parseCounts(raw),
    guardrail: parseGuardrail(evidence?.['guardrail']),
    tools: list(raw['tools'], parseTool),
    items: list(raw['items'], parseItem),
    truncated: raw['truncated'] === true,
    timedOut: evidence?.['agent_timed_out'] === true,
    stepLimit: evidence?.['agent_step_limit'] === true,
    finalAnswerMs: evidence === undefined ? undefined : count(evidence, 'final_answer_ms'),
  };
}

function sumOf(values: readonly (number | undefined)[]): number | undefined {
  const known = values.filter((value): value is number => value !== undefined);
  return known.length === 0 ? undefined : known.reduce((total, value) => total + value, 0);
}

function round1(value: number): number {
  return Math.round(value * 10) / 10;
}

function distinctToolsFigures(measured: readonly CaseTrajectory[]): { perCase: number | undefined; inRun: number | undefined } {
  const withTools = measured.filter((entry) => entry.distinctTools !== undefined);
  if (withTools.length === 0) return { perCase: undefined, inRun: undefined };
  const total = sumOf(withTools.map((entry) => entry.distinctTools)) ?? 0;
  const union = new Set(withTools.flatMap((entry) => entry.tools.map((tool) => `${tool.kind ?? ''}\u0000${tool.toolkitId ?? ''}\u0000${tool.name}`)));
  return { perCase: round1(total / withTools.length), inRun: union.size };
}

function redundantFigures(measured: readonly CaseTrajectory[]): { count: number | undefined; share: number | undefined } {
  const withFigure = measured.filter((entry) => entry.redundantCalls !== undefined);
  const redundant = sumOf(withFigure.map((entry) => entry.redundantCalls));
  const calls = withFigure.reduce((total, entry) => total + entry.toolCalls, 0);
  return { count: redundant, share: redundant === undefined || calls === 0 ? undefined : redundant / calls };
}

interface SeenCases {
  readonly inputs: Map<string, string>;
  readonly caseIds: Set<string>;
  readonly cases: Map<string, CaseTrajectory>;
  readonly stepLimit: Set<string>;
  readonly guardrails: Map<string, CaseGuardrail>;
}

/** Collapses the rows of each case: its facts are on every row, its trajectory on one. */
function collectCases(results: readonly EvalRunResult[]): SeenCases {
  const seen: SeenCases = { inputs: new Map(), caseIds: new Set(), cases: new Map(), stepLimit: new Set(), guardrails: new Map() };
  for (const result of results) {
    const id = result.dataset_case_id;
    seen.caseIds.add(id);
    noteEvidence(seen, id, result.evidence);
    const parsed = seen.cases.has(id) ? undefined : parseCase(result);
    if (parsed !== undefined) seen.cases.set(id, parsed);
  }
  return seen;
}

function noteEvidence(seen: SeenCases, id: string, evidence: Record<string, unknown> | undefined): void {
  const input = evidence?.['input'];
  if (typeof input === 'string' && !seen.inputs.has(id)) seen.inputs.set(id, input);
  if (evidence?.['agent_step_limit'] === true) seen.stepLimit.add(id);
  const guardrail = seen.guardrails.has(id) ? undefined : parseGuardrail(evidence?.['guardrail']);
  if (guardrail !== undefined) seen.guardrails.set(id, guardrail);
}

function untrackedCases(seen: SeenCases): UntrackedCase[] {
  const ids = new Set([...seen.stepLimit, ...[...seen.guardrails].filter(([, figures]) => figures.events > 0).map(([id]) => id)]);
  return [...ids]
    .filter((id) => !seen.cases.has(id))
    .map((id) => ({ caseId: id, input: seen.inputs.get(id), stepLimit: seen.stepLimit.has(id), guardrail: seen.guardrails.get(id) }));
}

/**
 * The trajectories of a run's cases, one per case (its facts are stored on every
 * result row of the case, so rows collapse by case id), or `undefined` when no
 * case has one. The step-limit flag and the guardrail figures are read from
 * every case, whether or not it recorded steps: a run blocked at its first
 * request has no steps and still has a guardrail event.
 */
export function summarizeTrajectory(results: readonly EvalRunResult[]): TrajectorySummary | undefined {
  const seen = collectCases(results);
  const { caseIds, cases, stepLimit, guardrails } = seen;
  if (cases.size === 0 && stepLimit.size === 0 && guardrails.size === 0) return undefined;
  const measured = [...cases.values()];
  const steps = measured.map((entry) => entry.steps);
  const tools = distinctToolsFigures(measured);
  const redundant = redundantFigures(measured);
  return {
    cases: measured,
    totalCases: caseIds.size,
    stepsP50: percentile(steps, 0.5),
    stepsP95: percentile(steps, 0.95),
    toolCalls: measured.reduce((total, entry) => total + entry.toolCalls, 0),
    toolErrors: measured.reduce((total, entry) => total + entry.toolErrors, 0),
    retries: measured.reduce((total, entry) => total + entry.retries, 0),
    distinctToolsPerCase: tools.perCase,
    distinctToolsInRun: tools.inRun,
    redundantCalls: redundant.count,
    redundantShare: redundant.share,
    guardrailEvents: sumOf([...guardrails.values()].map((entry) => entry.events)),
    guardrailCases: guardrails.size,
    guardrailTruncated: [...guardrails.values()].some((entry) => entry.truncated),
    countersRecorded: measured.filter((entry) => entry.distinctTools !== undefined).length,
    untracked: untrackedCases(seen),
    stepLimitCases: stepLimit.size,
    stepLimitCaseIds: [...stepLimit],
  };
}

/** The step that started `item`, when it is in the list and really is one level up. */
function parentOf(item: TrajectoryItem, bySeq: ReadonlyMap<number, TrajectoryItem>): TrajectoryItem | undefined {
  if (item.parentSeq === undefined || item.agentDepth === undefined) return undefined;
  const parent = bySeq.get(item.parentSeq);
  // A parent is always of a lower depth, so a bad record cannot make a loop.
  return parent?.agentDepth !== undefined && parent.agentDepth < item.agentDepth ? parent : undefined;
}

/**
 * The steps of a case, each sub-agent step under the step that started it
 * (issue 4154). Nothing is guessed: a step that names no agent stays in the
 * flat list, and a sub-agent step whose parent is not known (not recorded, or
 * cut from the list) goes to a group that names its agent.
 */
export function groupSteps(items: readonly TrajectoryItem[]): StepGroup[] {
  const bySeq = new Map(items.map((item) => [item.seq, item]));
  const children = new Map<number, TrajectoryItem[]>();
  const top: TrajectoryItem[] = [];
  for (const item of items) {
    const parent = parentOf(item, bySeq);
    if (parent === undefined) top.push(item);
    else children.set(parent.seq, [...(children.get(parent.seq) ?? []), item]);
  }
  const node = (item: TrajectoryItem): StepNode => ({ item, children: (children.get(item.seq) ?? []).map(node) });
  const groups: { orphanOf: StepGroup['orphanOf']; nodes: StepNode[] }[] = [];
  for (const item of top) {
    const orphanOf = item.agentDepth !== undefined && item.agentDepth > 0 ? { agent: item.agent } : undefined;
    const last = groups.at(-1);
    if (last !== undefined && (last.orphanOf === undefined) === (orphanOf === undefined) && last.orphanOf?.agent === orphanOf?.agent) {
      last.nodes.push(node(item));
    } else {
      groups.push({ orphanOf, nodes: [node(item)] });
    }
  }
  return groups;
}
