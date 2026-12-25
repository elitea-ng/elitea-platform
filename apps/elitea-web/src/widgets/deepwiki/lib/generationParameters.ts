/**
 * What a generation is started with (DWIKI-005), moved out of the old
 * generation panel when its controls moved into the header (issue 3989).
 *
 * A GENERATION NEEDS ONE SOURCE, and there are two kinds. A repository
 * toolkit arrives as `configuration.parameters.code_toolkit`, an integer
 * naming a configuration. An artifact folder arrives as
 * `artifact_configuration` inside the settings themselves and needs no
 * reference at all. A toolkit naming NEITHER is refused here rather than
 * sent — the facade's 400 would arrive as "the generation failed" with no
 * field to fix — and a toolkit naming both is refused by the facade, which is
 * why only one of them is ever put in the body.
 */
import { getArtifactSource, type RepositoryIdentity, type ToolkitSettings } from '@/entities/wiki';
import { readCommonSettings } from '@/features/wiki-settings';

/**
 * The run arguments a generation sends itself (the popover's choice), never
 * from the settings. The provider merges a tool argument over a configured
 * one only when it is truthy, so a saved `exclude_tests: true` left in the
 * configuration would overrule a run that turned it off.
 */
const RUN_ARGUMENTS = ['planner_type', 'planner_mode', 'exclude_tests'] as const;

function withoutRunArguments(parameters: Record<string, unknown>): Record<string, unknown> {
  for (const key of RUN_ARGUMENTS) delete parameters[key];
  return parameters;
}

/**
 * The popover's starting choice (issue 3994 L8): the planner and "skip tests"
 * the settings form saved, else Clustering with tests skipped.
 */
export function generationDefaults(settings: ToolkitSettings | undefined): {
  readonly planner: 'cluster' | 'deepagents';
  readonly excludeTests: boolean;
} {
  const saved = readCommonSettings(settings ?? {});
  return { planner: saved.planner === '' ? 'cluster' : saved.planner, excludeTests: saved.skipTests ?? true };
}

/** The configuration row the repository toolkit names: a row number, which stays a number (ADR-0068). */
function codeToolkitOf(settings: ToolkitSettings): number | null {
  const raw = settings['code_toolkit'] ?? settings['toolkit_configuration_code_toolkit'];
  const row = typeof raw === 'string' && /^[1-9]\d*$/.test(raw) ? Number(raw) : raw;
  return typeof row === 'number' && Number.isSafeInteger(row) && row > 0 ? row : null;
}

/**
 * The `configuration.parameters` a generation is started with; null when the
 * settings name no source at all.
 *
 * ONE SOURCE, NEVER TWO. A folder source travels in the settings themselves,
 * and the facade refuses a body naming a `code_toolkit` beside one with a 400
 * — so the reference is dropped here rather than spread in, which is what a
 * toolkit that used to name a repository still carries.
 */
export function generationParameters(settings: ToolkitSettings): Record<string, unknown> | null {
  if (getArtifactSource(settings) === null) {
    const codeToolkit = codeToolkitOf(settings);
    return codeToolkit === null ? null : withoutRunArguments({ ...settings, code_toolkit: codeToolkit });
  }
  const parameters: Record<string, unknown> = { ...settings };
  delete parameters['code_toolkit'];
  delete parameters['toolkit_configuration_code_toolkit'];
  return withoutRunArguments(parameters);
}

/**
 * What the hero names as the source a generation will read (issue 3989), so a
 * wrong one is spotted before the run: a folder `bucket/prefix`, else the
 * configured repository; and the branch.
 */
export function generationSourceLabel(
  settings: ToolkitSettings | undefined,
  identity: RepositoryIdentity | null,
): { readonly source: string; readonly branch: string } | null {
  const folder = settings === undefined ? null : getArtifactSource(settings);
  const branch = identity?.branch ?? (typeof settings?.['branch'] === 'string' ? settings['branch'] : '');
  if (folder !== null) return { source: folder.prefix === '' ? folder.bucket : `${folder.bucket}/${folder.prefix}`, branch };
  const repository = identity?.repository ?? '';
  return repository === '' ? null : { source: repository, branch };
}

/**
 * A `page_progress` count, as `framesFromPoll` puts it on a step's metadata
 * (issue 3985). A run whose engine sends no counts (the e2e fixture runner)
 * has none, and the card shows the step instead.
 */
export interface PageCounts {
  readonly done: number;
  readonly total: number;
  readonly failed: number;
}

interface StepLike {
  readonly metadata?: Record<string, unknown> | undefined;
}

function countsOf(step: StepLike): (PageCounts & { readonly title: string | undefined }) | null {
  const raw = step.metadata?.['page_progress'];
  if (typeof raw !== 'object' || raw === null) return null;
  const { done, total, failed, title } = raw as Record<string, unknown>;
  if (typeof done !== 'number' || typeof total !== 'number' || typeof failed !== 'number') return null;
  return { done, total, failed, title: typeof title === 'string' ? title : undefined };
}

/** The latest page counts of a run, and the pages it has written so far, in order. */
export function runPages(steps: readonly StepLike[]): { readonly counts: PageCounts | null; readonly written: readonly string[] } {
  let counts: PageCounts | null = null;
  const written: string[] = [];
  for (const step of steps) {
    const read = countsOf(step);
    if (read === null) continue;
    counts = { done: read.done, total: read.total, failed: read.failed };
    if (read.title !== undefined && !written.includes(read.title)) written.push(read.title);
  }
  return { counts, written };
}
